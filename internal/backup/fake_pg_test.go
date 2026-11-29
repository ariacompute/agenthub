package backup

// A wire level PostgreSQL stub.
//
// Most of copy.go's failure arms are the answers a damaged server gives: a
// catalogue query that errors, a column that comes back as the wrong type, a
// result set that breaks after its first row. A healthy database cannot produce
// any of them, and the alternative — a seam in production code that every query
// would have to pass through — is worse than a test double at the protocol
// boundary.
//
// The stub speaks just enough of the frontend/backend protocol for pgx in
// simple-query mode: the startup handshake, then one CommandComplete (or a
// RowDescription + DataRows) per 'Q'. It is the same idea as the fake pg_dump
// shell script the pg_dump engine tests already use: the peer is replaced, the
// code under test is not.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// Type OIDs the stub can report. A row described as int4 but scanned into a
// string is how a column-level mismatch surfaces.
const (
	oidText = 25
	oidInt2 = 21
	oidInt4 = 23
	oidInt8 = 20
)

// pgReply is what the stub answers to one statement.
type pgReply struct {
	// oids is the type of each column, text where it is missing.
	oids []uint32
	// rows is the result set. nil means "no rows in the reply", which is how a
	// statement with only a command tag is written.
	rows [][]*string
	// tag is the CommandComplete tag, "SELECT 1" by default.
	tag string
	// err, when set, is answered with an ErrorResponse: on its own for a
	// statement, or after the rows listed above for a result set that breaks
	// halfway.
	err string
}

// pgText is a non-null text value.
func pgText(s string) *string { return &s }

// pgOK is the default answer for every statement the engine issues: an empty
// catalogue, one table, no triggers, so a caller can override exactly the one
// query its case is about.
func pgOK(sql string) pgReply {
	switch {
	case strings.Contains(sql, "set_config"):
		return pgReply{tag: "SELECT 1"}
	case strings.Contains(sql, "information_schema.tables"):
		return pgReply{rows: [][]*string{{pgText("tasks")}}, tag: "SELECT 1"}
	case strings.Contains(sql, "information_schema.columns"):
		return pgReply{rows: [][]*string{{pgText("id")}}, tag: "SELECT 1"}
	case strings.Contains(sql, "schema_migrations"):
		return pgReply{tag: "SELECT 0"}
	case strings.Contains(sql, "count(*)"):
		return pgReply{oids: []uint32{oidInt8}, rows: [][]*string{{pgText("0")}}, tag: "SELECT 1"}
	case strings.Contains(sql, "pg_trigger"):
		return pgReply{tag: "SELECT 0"}
	case strings.Contains(sql, "table_constraints"):
		return pgReply{tag: "SELECT 0"}
	case strings.Contains(sql, "pg_attribute"):
		return pgReply{tag: "SELECT 0"}
	case strings.Contains(sql, "pg_namespace"):
		return pgReply{tag: "SELECT 0"}
	case strings.Contains(sql, "current_schema()"):
		return pgReply{rows: [][]*string{{pgText("public")}}, tag: "SELECT 1"}
	case strings.HasPrefix(sql, "begin"), strings.HasPrefix(sql, "commit"), strings.HasPrefix(sql, "rollback"):
		return pgReply{tag: strings.ToUpper(strings.Fields(sql)[0])}
	case strings.HasPrefix(sql, "TRUNCATE"):
		return pgReply{tag: "TRUNCATE TABLE"}
	}
	return pgReply{tag: "SELECT 0"}
}

// fakePostgres is the stub server. handler runs on the server goroutine, so it
// must not touch *testing.T.
type fakePostgres struct {
	ln      net.Listener
	handler func(sql string) pgReply
	// maxConns stops listening after that many connections, so the second
	// connect() of an engine fails the way a server that went away does.
	maxConns int

	mu      sync.Mutex
	accepts int
	queries []string
	wg      sync.WaitGroup
}

// startFakePostgres serves handler on a loopback port and returns the DSN for
// it. The DSN asks pgx for the simple protocol, which is the only protocol the
// stub implements.
func startFakePostgres(t *testing.T, maxConns int, handler func(string) pgReply) *fakePostgres {
	t.Helper()
	if handler == nil {
		handler = pgOK
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stub: %v", err)
	}
	s := &fakePostgres{ln: ln, handler: handler, maxConns: maxConns}
	// The accept loop is counted before it starts, and it is the loop that adds
	// a connection's goroutine. Without this the counter can be zero when the
	// cleanup calls Wait, the Wait returns, and the loop adds its first
	// connection afterwards: a WaitGroup must never be Add-ed once Wait has
	// returned on a zero counter, and -race reports it as a data race between
	// this goroutine's start and the cleanup.
	s.wg.Add(1)
	go s.accept()
	t.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *fakePostgres) dsn() string {
	return fmt.Sprintf("postgres://agenthub@%s/agenthub?sslmode=disable&default_query_exec_mode=simple_protocol", s.ln.Addr())
}

// statements returns the SQL the stub was asked to run, for a case that wants
// to prove a query was reached at all.
func (s *fakePostgres) statements() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.queries...)
}

func (s *fakePostgres) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.accepts++
		over := s.maxConns > 0 && s.accepts > s.maxConns
		s.mu.Unlock()
		if over {
			_ = conn.Close()
			_ = s.ln.Close()
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(conn)
		}()
	}
}

func (s *fakePostgres) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	if err := s.handshake(conn); err != nil {
		return
	}
	for {
		typ, body, err := readFrontend(conn)
		if err != nil {
			return
		}
		switch typ {
		case 'Q':
			sql := strings.TrimSpace(strings.TrimRight(string(body), "\x00"))
			s.mu.Lock()
			s.queries = append(s.queries, sql)
			s.mu.Unlock()
			if isCopyIn(sql) && !drainCopyIn(conn) {
				return
			}
			if !s.reply(conn, s.handler(sql)) {
				return
			}
		case 'X':
			return
		}
	}
}

// isCopyIn reports whether sql starts a COPY ... FROM STDIN.
func isCopyIn(sql string) bool {
	up := strings.ToUpper(sql)
	return strings.HasPrefix(up, "COPY ") && strings.Contains(up, "FROM STDIN")
}

// drainCopyIn consumes the client's copy stream before the stub answers.
//
// PostgreSQL reads COPY ... FROM STDIN to its end before it replies, and pgx
// streams the data from a goroutine of its own as soon as the query is
// flushed. Answering a refusal before that stream ends makes the sending
// goroutine fail on the closed socket, so the caller sees "write: broken pipe"
// instead of the refusal the handler wrote - which table was refused would be
// lost, and the outcome would depend on socket buffering.
//
// It reports whether the connection is still usable. CopyFail ends the stream
// too: the client gave up, and the handler's answer still stands.
func drainCopyIn(conn net.Conn) bool {
	for {
		typ, _, err := readFrontend(conn)
		if err != nil {
			return false
		}
		switch typ {
		case 'c', 'f': // CopyDone, CopyFail
			return true
		case 'X': // Terminate
			return false
		}
	}
}

// handshake answers the startup message, including a TLS probe with "no".
func (s *fakePostgres) handshake(conn net.Conn) error {
	for {
		var size int32
		if err := binary.Read(conn, binary.BigEndian, &size); err != nil {
			return err
		}
		if size < 8 {
			return fmt.Errorf("stub: startup packet of %d byte(s)", size)
		}
		body := make([]byte, size-4)
		if _, err := io.ReadFull(conn, body); err != nil {
			return err
		}
		switch binary.BigEndian.Uint32(body[:4]) {
		case 80877103, 80877104: // SSLRequest, GSSENCRequest
			if _, err := conn.Write([]byte{'N'}); err != nil {
				return err
			}
			continue
		}
		break
	}
	var out bytes.Buffer
	out.Write(backendMessage('R', int32Payload(0)))
	out.Write(backendMessage('S', parameterStatus("server_version", "15.0")))
	out.Write(backendMessage('S', parameterStatus("client_encoding", "UTF8")))
	out.Write(backendMessage('S', parameterStatus("standard_conforming_strings", "on")))
	out.Write(backendMessage('K', int32Pair(1, 2)))
	out.Write(backendMessage('Z', []byte{'I'}))
	_, err := conn.Write(out.Bytes())
	return err
}

// reply writes one statement's answer. It reports whether the connection is
// still usable.
func (s *fakePostgres) reply(conn net.Conn, r pgReply) bool {
	var out bytes.Buffer
	if r.rows != nil {
		cols := 1
		if len(r.rows) > 0 {
			cols = len(r.rows[0])
		}
		out.Write(backendMessage('T', columnDescription(cols, r.oids)))
		for _, row := range r.rows {
			out.Write(backendMessage('D', dataRow(row)))
		}
	}
	tag := r.tag
	if tag == "" {
		tag = "SELECT 1"
	}
	if r.err != "" {
		out.Write(backendMessage('E', errorResponse(r.err)))
	} else {
		out.Write(backendMessage('C', append([]byte(tag), 0)))
	}
	out.Write(backendMessage('Z', []byte{'I'}))
	if _, err := conn.Write(out.Bytes()); err != nil {
		return false
	}
	return r.err == ""
}

// readFrontend reads one typed frontend message.
func readFrontend(conn net.Conn) (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return 0, nil, err
	}
	size := binary.BigEndian.Uint32(head[1:])
	if size < 4 {
		return 0, nil, fmt.Errorf("stub: frontend message of %d byte(s)", size)
	}
	body := make([]byte, size-4)
	if _, err := io.ReadFull(conn, body); err != nil {
		return 0, nil, err
	}
	return head[0], body, nil
}

func backendMessage(typ byte, payload []byte) []byte {
	buf := []byte{typ, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(buf[1:], uint32(len(payload)+4))
	return append(buf, payload...)
}

func int32Payload(v int32) []byte {
	buf := make([]byte, 4)
	binary.BigEndian.PutUint32(buf, uint32(v))
	return buf
}

func int32Pair(a, b int32) []byte {
	buf := make([]byte, 8)
	binary.BigEndian.PutUint32(buf[:4], uint32(a))
	binary.BigEndian.PutUint32(buf[4:], uint32(b))
	return buf
}

func parameterStatus(key, value string) []byte {
	buf := append([]byte(key), 0)
	return append(buf, append([]byte(value), 0)...)
}

func columnDescription(cols int, oids []uint32) []byte {
	buf := make([]byte, 2)
	binary.BigEndian.PutUint16(buf, uint16(cols))
	for i := 0; i < cols; i++ {
		buf = append(buf, fmt.Sprintf("c%d", i)...)
		buf = append(buf, 0)
		// table oid and attnum stay zero.
		oid := uint32(oidText)
		if i < len(oids) && oids[i] != 0 {
			oid = oids[i]
		}
		var fixed [18]byte
		binary.BigEndian.PutUint32(fixed[6:10], oid)
		binary.BigEndian.PutUint16(fixed[10:12], ^uint16(0)) // typlen -1
		binary.BigEndian.PutUint32(fixed[12:16], ^uint32(0)) // typmod -1
		buf = append(buf, fixed[:]...)
	}
	return buf
}

func dataRow(values []*string) []byte {
	buf := make([]byte, 2)
	binary.BigEndian.PutUint16(buf, uint16(len(values)))
	for _, v := range values {
		if v == nil {
			var null int32 = -1
			var raw [4]byte
			binary.BigEndian.PutUint32(raw[:], uint32(null))
			buf = append(buf, raw[:]...)
			continue
		}
		var raw [4]byte
		binary.BigEndian.PutUint32(raw[:], uint32(len(*v)))
		buf = append(buf, raw[:]...)
		buf = append(buf, *v...)
	}
	return buf
}

func errorResponse(message string) []byte {
	buf := []byte{'S'}
	buf = append(buf, "ERROR\x00"...)
	buf = append(buf, 'V')
	buf = append(buf, "ERROR\x00"...)
	buf = append(buf, 'C')
	buf = append(buf, "XX000\x00"...)
	buf = append(buf, 'M')
	buf = append(buf, message...)
	buf = append(buf, 0, 0)
	return buf
}

// TestFakePostgresReadsTheCopyStreamBeforeAnswering pins the one ordering the
// stub has to get right.
//
// PostgreSQL reads COPY ... FROM STDIN to its end before it answers, and pgx
// streams the rows from a goroutine of its own as soon as the query is
// flushed. A stub that answers first closes the connection under that
// goroutine, so the caller reports "write: broken pipe" instead of which table
// was refused - and which of the two errors wins depends on socket buffering
// and scheduling, which is how the same test passed on a developer machine and
// failed in CI.
func TestFakePostgresReadsTheCopyStreamBeforeAnswering(t *testing.T) {
	answered := make(chan struct{}, 1)
	srv := startFakePostgres(t, 0, func(sql string) pgReply {
		if isCopyIn(sql) {
			select {
			case answered <- struct{}{}:
			default:
			}
		}
		return pgReply{err: "stub: copy in refused"}
	})
	conn := dialStub(t, srv)
	defer func() { _ = conn.Close() }()

	writeQuery(t, conn, `COPY "tasks" ("id") FROM STDIN`)
	// The handler runs on the connection goroutine right after the query, so a
	// stub that answers early signals this within microseconds. Waiting is only
	// how "must not happen yet" is observed; the fixed stub never answers here,
	// so a slow machine can delay the red but never produce one.
	select {
	case <-answered:
		t.Fatal("the stub answered the COPY before the client finished sending its rows")
	case <-time.After(copyAnswerDelay):
	}

	writeFrontend(t, conn, 'd', []byte("1\n"))
	writeFrontend(t, conn, 'c', nil)
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("the stub never answered after the copy stream ended")
	}
	if typ := readBackend(t, conn); typ != 'E' {
		t.Fatalf("first backend message after the copy stream = %q, want an error", typ)
	}
}

// copyAnswerDelay is how long the stub is watched for an answer that must not
// come: three orders of magnitude above the moment the handler would run.
const copyAnswerDelay = 250 * time.Millisecond

// dialStub connects to the stub and completes the startup handshake.
func dialStub(t *testing.T, s *fakePostgres) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", s.ln.Addr().String())
	if err != nil {
		t.Fatalf("dial the stub: %v", err)
	}
	payload := []byte{0, 3, 0, 0} // protocol 3.0
	payload = append(payload, "user\x00agenthub\x00\x00"...)
	startup := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(startup, uint32(len(startup)))
	copy(startup[4:], payload)
	if _, err := conn.Write(startup); err != nil {
		t.Fatalf("write the startup packet: %v", err)
	}
	for {
		if typ := readBackend(t, conn); typ == 'Z' {
			return conn
		}
	}
}

// writeQuery sends one simple-protocol query.
func writeQuery(t *testing.T, conn net.Conn, sql string) {
	t.Helper()
	writeFrontend(t, conn, 'Q', append([]byte(sql), 0))
}

// writeFrontend sends one typed frontend message.
func writeFrontend(t *testing.T, conn net.Conn, typ byte, body []byte) {
	t.Helper()
	msg := make([]byte, 5+len(body))
	msg[0] = typ
	binary.BigEndian.PutUint32(msg[1:], uint32(4+len(body)))
	copy(msg[5:], body)
	if _, err := conn.Write(msg); err != nil {
		t.Fatalf("write the %q message: %v", typ, err)
	}
}

// readBackend reads one backend message and returns its type, dropping the body.
func readBackend(t *testing.T, conn net.Conn) byte {
	t.Helper()
	var head [5]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		t.Fatalf("read a backend message: %v", err)
	}
	size := binary.BigEndian.Uint32(head[1:])
	if size < 4 {
		t.Fatalf("backend message of %d byte(s)", size)
	}
	if _, err := io.CopyN(io.Discard, conn, int64(size-4)); err != nil {
		t.Fatalf("read a backend message body: %v", err)
	}
	return head[0]
}
