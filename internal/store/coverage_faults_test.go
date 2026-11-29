package store

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"
)

// This file holds the fault injector the statement-level error branches share.
//
// A closed pool (coverage_helpers_test.go) fails every statement, which is
// enough for a method that runs one. A method that runs five — update, re-read,
// count, delete, insert — needs to fail exactly one of them, otherwise the
// branch it reaches is always the first. GORM's callback chain is the seam: the
// built-in callbacks skip their work when db.Error is already set, so a callback
// that fails the n-th call produces precisely what a driver error on that call
// would produce, without a broken database and without a production change.

// errStatementFault is what an injected statement fails with. The repositories
// only test the error for nil or wrap it, so its text never matters.
var errStatementFault = errors.New("store test: statement failed")

// faultHooks maps the family name a case uses onto the gorm callback that runs
// that kind of statement.
var faultHooks = map[string]string{
	"query":  "gorm:query",
	"create": "gorm:create",
	"update": "gorm:update",
	"delete": "gorm:delete",
	"raw":    "gorm:raw",
	"row":    "gorm:row",
}

// faultSeq numbers the registered callbacks: gorm appends instead of replacing,
// and a duplicate name would leave two live hooks behind.
var faultSeq atomic.Int64

// failNthStatement makes the n-th statement of family fail on db. The failure
// is reported only once: later calls behave normally, so a case can keep using
// the pool for its assertions and cleanup.
func failNthStatement(t *testing.T, db *gorm.DB, family string, n int) {
	t.Helper()
	hook, ok := faultHooks[family]
	if !ok {
		t.Fatalf("unknown statement family %q", family)
	}
	var seen atomic.Int64
	name := fmt.Sprintf("store:test:fault:%s:%d", family, faultSeq.Add(1))
	fn := func(tx *gorm.DB) {
		if int(seen.Add(1)) == n {
			_ = tx.AddError(errStatementFault)
		}
	}
	var err error
	switch family {
	case "query":
		err = db.Callback().Query().Before(hook).Register(name, fn)
	case "create":
		err = db.Callback().Create().Before(hook).Register(name, fn)
	case "update":
		err = db.Callback().Update().Before(hook).Register(name, fn)
	case "delete":
		err = db.Callback().Delete().Before(hook).Register(name, fn)
	case "raw":
		err = db.Callback().Raw().Before(hook).Register(name, fn)
	case "row":
		err = db.Callback().Row().Before(hook).Register(name, fn)
	}
	if err != nil {
		t.Fatalf("register %s fault: %v", family, err)
	}
}

// execSQL runs one fixture statement and fails the case when the database
// refuses it.
func execSQL(t *testing.T, db *gorm.DB, sql string, args ...any) {
	t.Helper()
	if err := db.Exec(sql, args...).Error; err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// expectStatementFault runs fn with the n-th statement of family failing and
// asserts the call reported the injected error rather than swallowing it.
func expectStatementFault(t *testing.T, db *gorm.DB, family string, n int, fn func() error) {
	t.Helper()
	failNthStatement(t, db, family, n)
	if err := fn(); !errors.Is(err, errStatementFault) {
		t.Fatalf("error = %v, want the injected %s failure", err, family)
	}
}
