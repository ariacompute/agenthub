// Package store wraps PostgreSQL connectivity, the embedded migrations, the
// demo seed and the GORM repository implementations the registry and the hub
// delegate to.
//
// Persistence is mandatory for a real deployment: Open refuses an empty DSN and
// config.Validate refuses to start without DATABASE_URL. Unit tests never touch
// this package — the registry and the hub keep their in-memory behaviour unless
// a repository is injected.
package store

import (
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// ErrNoDatabase indicates DATABASE_URL is unset: callers must fail fast rather
// than degrade silently to a state that looks healthy.
var ErrNoDatabase = errors.New("DATABASE_URL is not configured")

// Redacted is the placeholder written over every secret in a logged DSN.
const Redacted = "REDACTED"

// OpenOptions tunes how the pool is opened.
type OpenOptions struct {
	// Debug turns GORM's SQL logging up to Info.
	Debug bool
	// RLSEnforce keeps the row level security policies binding (default). When
	// false the DSN carries `options=-c app.system=on`, so every policy in
	// 026_rls_policies.sql passes and the instance behaves like it did before
	// the policies existed. The caller is responsible for logging the warning.
	RLSEnforce bool
}

// Open establishes a PostgreSQL connection and verifies it with a ping.
func Open(dsn string, debug bool) (*gorm.DB, error) {
	return OpenWithOptions(dsn, OpenOptions{Debug: debug, RLSEnforce: true})
}

// OpenWithOptions is Open with the row level security switch.
func OpenWithOptions(dsn string, opts OpenOptions) (*gorm.DB, error) {
	if dsn == "" {
		return nil, ErrNoDatabase
	}
	if !opts.RLSEnforce {
		dsn = relaxRLS(dsn)
	}
	level := gormlogger.Warn
	if opts.Debug {
		level = gormlogger.Info
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		// Record-not-found is an expected outcome here (it maps onto
		// ErrNotFound), so it must not be logged as a failure.
		Logger: gormlogger.New(log.New(os.Stdout, "", log.LstdFlags), gormlogger.Config{
			SlowThreshold:             500 * time.Millisecond,
			LogLevel:                  level,
			IgnoreRecordNotFoundError: true,
			Colorful:                  false,
		}),
		PrepareStmt: true,
	})
	if err != nil {
		return nil, fmt.Errorf("store: open postgres: %w", err)
	}
	// The postgres dialector always exposes its *sql.DB (with PrepareStmt the
	// handle is reached through GetDBConn), so there is no error to report.
	sqlDB, _ := db.DB()
	maxOpen, maxIdle, lifetime := dbPoolFromEnv()
	sqlDB.SetMaxOpenConns(maxOpen)
	sqlDB.SetMaxIdleConns(maxIdle)
	sqlDB.SetConnMaxLifetime(lifetime)
	// gorm.Open already pinged the pool: the dialector's Initialize does it
	// unless DisableAutomaticPing is set, and this config never sets it.
	slog.Info("store: connected", "dsn", RedactDSN(dsn))
	return db, nil
}

// dbPoolFromEnv returns the connection-pool sizing. Each value can be overridden
// by an environment variable so an operator can tune throughput without a rebuild;
// sensible defaults apply when they are unset.
func dbPoolFromEnv() (maxOpen, maxIdle int, lifetime time.Duration) {
	maxOpen = atoiEnv("AGENTHUB_DB_MAX_OPEN_CONNS", 25)
	maxIdle = atoiEnv("AGENTHUB_DB_MAX_IDLE_CONNS", 10)
	lifetime = durationEnv("AGENTHUB_DB_CONN_MAX_LIFETIME", 30*time.Minute)
	if maxOpen < 1 {
		maxOpen = 25
	}
	if maxIdle < 1 || maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	if lifetime <= 0 {
		lifetime = 30 * time.Minute
	}
	return maxOpen, maxIdle, lifetime
}

// atoiEnv reads an integer environment variable, returning def when unset or
// unparsable.
func atoiEnv(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// durationEnv reads a duration environment variable (e.g. "30m"), returning def
// when unset or unparsable.
func durationEnv(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// Ping verifies the connection is still usable.
func Ping(db *gorm.DB) error {
	if db == nil {
		return ErrNoDatabase
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Ping()
}

// Close releases the connection pool.
func Close(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	if err := sqlDB.Close(); err != nil {
		return fmt.Errorf("store: close: %w", err)
	}
	slog.Info("store: disconnected")
	return nil
}

// RedactDSN scrubs the password from a connection string so a DSN can be
// logged. Secrets never reach the log verbatim (see AGENTS.md).
func RedactDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		// A DSN url.Parse cannot split must degrade to a placeholder instead of
		// being echoed back with its secrets intact.
		return "<dsn " + Redacted + ">"
	}
	if u.User != nil {
		if _, hasPassword := u.User.Password(); hasPassword {
			u.User = url.UserPassword(u.User.Username(), Redacted)
		}
	}
	q := u.Query()
	for _, key := range []string{"password", "sslpassword", "passfile"} {
		if _, ok := q[key]; ok {
			q.Set(key, Redacted)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// relaxRLS rewrites a DSN so every connection it opens reports the system
// identity, which is what makes the row level security policies pass. It is the
// implementation of AGENTHUB_RLS=off and exists only so a developer box or a
// test run can skip the policies; production is expected to keep them on.
//
// The setting travels as a libpq option because it has to be in force before the
// first query: an ALTER after connecting would leave the pool's other
// connections (and the time before the first request) unprotected.
func relaxRLS(dsn string) string {
	const setting = "-c app.system=on"
	if u, err := url.Parse(dsn); err == nil && u.Scheme != "" {
		q := u.Query()
		if existing := q.Get("options"); existing != "" {
			q.Set("options", existing+" "+setting)
		} else {
			q.Set("options", setting)
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " options='" + setting + "'"
}
