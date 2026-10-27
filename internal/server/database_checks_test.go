package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestDatabaseTestEndpoint pins POST /api/databases/{id}/test and the list's
// lastCheck: a database never connected to lists null, a test of a good one
// records ok, a test of one with bad credentials is still a 200 — ok false
// with the error — and the list shows that error. Another team's database
// is a JSON 404. DB-backed.
func TestDatabaseTestEndpoint(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	good := insertTestDatabaseTitled(t, s, uid, "Good")
	bad := insertTestDatabaseTitled(t, s, uid, "Bad")
	if _, err := s.db.Exec(ctx, `UPDATE databases SET password = $1 WHERE id = $2`,
		mustSealSecret(t, "not-the-password"), bad); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, `UPDATE databases SET "user" = 'dashql_no_such_role' WHERE id = $1`, bad); err != nil {
		t.Fatal(err)
	}

	type result struct {
		OK        bool       `json:"ok"`
		Error     *string    `json:"error"`
		CheckedAt *time.Time `json:"checkedAt"`
	}
	test := func(as, id int64) (int, result) {
		t.Helper()
		rec := httptest.NewRecorder()
		path := "/api/databases/" + strconv.FormatInt(id, 10) + "/test"
		s.routeDatabaseDetail(rec, withTestUser(httptest.NewRequest(http.MethodPost, path, nil), as))
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("content type %q: %s", ct, rec.Body.String())
		}
		var r result
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			t.Fatalf("decode: %v: %s", err, rec.Body.String())
		}
		return rec.Code, r
	}
	list := func() map[int64]*DatabaseCheck {
		t.Helper()
		rec := httptest.NewRecorder()
		s.routeDatabases(rec, withTestUser(httptest.NewRequest(http.MethodGet, "/api/databases", nil), uid))
		var body struct {
			Databases []json.RawMessage `json:"databases"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode list: %v: %s", err, rec.Body.String())
		}
		out := map[int64]*DatabaseCheck{}
		for _, raw := range body.Databases {
			if !strings.Contains(string(raw), `"lastCheck":`) {
				t.Fatalf("lastCheck missing from %s", raw)
			}
			var d Database
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatal(err)
			}
			out[d.ID] = d.LastCheck
		}
		return out
	}

	if checks := list(); checks[good] != nil || checks[bad] != nil {
		t.Fatalf("never-checked databases should list lastCheck null: %+v", checks)
	}

	code, r := test(uid, good)
	if code != http.StatusOK || !r.OK || r.Error != nil || r.CheckedAt == nil {
		t.Fatalf("good database: %d %+v", code, r)
	}
	code, r = test(uid, bad)
	if code != http.StatusOK || r.OK || r.Error == nil || !strings.Contains(*r.Error, `could not connect to "Bad"`) {
		t.Fatalf("bad database: %d %+v", code, r)
	}

	checks := list()
	if c := checks[good]; c == nil || c.Error != nil {
		t.Fatalf("good database should list ok: %+v", c)
	}
	if c := checks[bad]; c == nil || c.Error == nil || *c.Error != *r.Error {
		t.Fatalf("bad database should list its error %q: %+v", *r.Error, c)
	}

	_, other := newTestAgentServer(t)
	if code, _ := test(other, good); code != http.StatusNotFound {
		t.Fatalf("another team's database should be 404, got %d", code)
	}
	if code, _ := test(uid, 1<<60); code != http.StatusNotFound {
		t.Fatalf("a missing database should be 404, got %d", code)
	}
}

// TestDatabaseCheckThrottle: connectDatabase records each attempt, but an
// unchanged outcome is written at most once a minute; a changed outcome is
// written at once, and a forced write always is. DB-backed.
func TestDatabaseCheckThrottle(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	id := insertTestDatabase(t, s, uid)

	stored := func() (time.Time, *string) {
		t.Helper()
		c, err := s.databaseCheck(ctx, id)
		if err != nil || c == nil {
			t.Fatalf("check: %+v %v", c, err)
		}
		return c.At, c.Error
	}
	age := func(d string) {
		t.Helper()
		if _, err := s.db.Exec(ctx, `UPDATE database_checks SET checked_at = checked_at - $2::interval WHERE database_id = $1`, id, d); err != nil {
			t.Fatal(err)
		}
	}

	conn, err := s.connectDatabase(ctx, teamOf(uid), id)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close(ctx)
	first, e := stored()
	if e != nil {
		t.Fatalf("a connection that worked should record no error: %q", *e)
	}

	age("30 seconds")
	before, _ := stored()
	if c := s.recordDatabaseCheck(ctx, id, nil, false); c != nil {
		t.Fatalf("an unchanged outcome within a minute should not be written: %+v", c)
	}
	if at, _ := stored(); !at.Equal(before) {
		t.Fatalf("checked_at moved from %v to %v", before, at)
	}

	if c := s.recordDatabaseCheck(ctx, id, errors.New("boom"), false); c == nil || c.Error == nil || *c.Error != "boom" {
		t.Fatalf("a changed outcome should be written at once: %+v", c)
	}
	if c := s.recordDatabaseCheck(ctx, id, nil, false); c == nil || c.Error != nil {
		t.Fatalf("recovering should be written at once: %+v", c)
	}

	age("2 minutes")
	if c := s.recordDatabaseCheck(ctx, id, nil, false); c == nil || !c.At.After(first.Add(-time.Second)) {
		t.Fatalf("an unchanged outcome older than a minute should be written: %+v", c)
	}
	if c := s.recordDatabaseCheck(ctx, id, nil, true); c == nil {
		t.Fatal("a forced write should always be written")
	}

	long := strings.Repeat("é", databaseCheckMaxError+50)
	if c := s.recordDatabaseCheck(ctx, id, errors.New(long), false); c == nil || len([]rune(*c.Error)) != databaseCheckMaxError {
		t.Fatalf("a long error should be cut to %d characters: %+v", databaseCheckMaxError, c)
	}
}

// TestDatabaseCheckIgnoresCancellation: a connection that fails because the
// caller gave up says nothing about the database, so nothing is recorded.
// DB-backed.
func TestDatabaseCheckIgnoresCancellation(t *testing.T) {
	s, uid := newTestAgentServer(t)
	id := insertTestDatabase(t, s, uid)

	// The row is fetched first, so it is the dial the cancellation fails.
	row, err := s.fetchDatabase(context.Background(), teamOf(uid), id)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if conn, err := s.connectDatabaseRow(ctx, row); err == nil {
		conn.Close(context.Background())
		t.Fatal("connecting with a cancelled context should fail")
	}
	if c, err := s.databaseCheck(context.Background(), id); err != nil || c != nil {
		t.Fatalf("a cancelled connection should record nothing: %+v %v", c, err)
	}
}

// TestDatabaseTestTimesOut: a database that accepts the connection and then
// never answers the ping fails the test once databaseTestTimeout passes —
// recorded as a failure like any other, not dropped as a cancellation.
// DB-backed.
func TestDatabaseTestTimesOut(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	addr := silentPostgres(t)
	id := insertTestDatabaseTitled(t, s, uid, "Silent")
	if _, err := s.db.Exec(ctx, `UPDATE databases SET host = $1, port = $2 WHERE id = $3`,
		addr.IP.String(), addr.Port, id); err != nil {
		t.Fatal(err)
	}
	// The handshake completes, so it is the ping that hangs.
	row, err := s.fetchDatabase(ctx, teamOf(uid), id)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := s.connectDatabaseRow(ctx, row)
	if err != nil {
		t.Fatalf("the silent server should accept the connection: %v", err)
	}
	conn.Close(ctx)

	prev := databaseTestTimeout
	databaseTestTimeout = 300 * time.Millisecond
	t.Cleanup(func() { databaseTestTimeout = prev })

	rec := httptest.NewRecorder()
	path := "/api/databases/" + strconv.FormatInt(id, 10) + "/test"
	start := time.Now()
	s.routeDatabaseDetail(rec, withTestUser(httptest.NewRequest(http.MethodPost, path, nil), uid))
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the test took %s, past its %s timeout", took, databaseTestTimeout)
	}
	var r struct {
		OK    bool    `json:"ok"`
		Error *string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatalf("decode: %v: %s", err, rec.Body.String())
	}
	want := `could not ping "Silent": timed out after 300ms`
	if rec.Code != http.StatusOK || r.OK || r.Error == nil || *r.Error != want {
		t.Fatalf("a hung ping: %d %s, want ok false with %q", rec.Code, rec.Body.String(), want)
	}
	if c, err := s.databaseCheck(ctx, id); err != nil || c == nil || c.Error == nil || *c.Error != want {
		t.Fatalf("a hung ping should be recorded as a failure: %+v %v", c, err)
	}
}

// TestDatabaseTestCancelledRecordsNothing: a test whose request ends while
// the ping hangs leaves the stored check alone — the connect that worked
// before it is not recorded as "connected" over an earlier failure, since
// the test never finished. DB-backed.
func TestDatabaseTestCancelledRecordsNothing(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	addr := silentPostgres(t)
	id := insertTestDatabaseTitled(t, s, uid, "Silent")
	if _, err := s.db.Exec(ctx, `UPDATE databases SET host = $1, port = $2 WHERE id = $3`,
		addr.IP.String(), addr.Port, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO database_checks (database_id, checked_at, error)
		VALUES ($1, now() - interval '1 hour', 'old failure')`, id); err != nil {
		t.Fatal(err)
	}
	before, err := s.databaseCheck(ctx, id)
	if err != nil || before == nil {
		t.Fatalf("seeded check: %+v %v", before, err)
	}

	// The request ends well inside databaseTestTimeout, during the ping.
	rctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	path := "/api/databases/" + strconv.FormatInt(id, 10) + "/test"
	req := httptest.NewRequest(http.MethodPost, path, nil).WithContext(rctx)
	s.routeDatabaseDetail(rec, withTestUser(req, uid))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a cancelled test: %d %s, want 503", rec.Code, rec.Body.String())
	}

	after, err := s.databaseCheck(ctx, id)
	if err != nil || after == nil || after.Error == nil || *after.Error != "old failure" || !after.At.Equal(before.At) {
		t.Fatalf("a cancelled test should leave the old failure %+v, got %+v (%v)", before, after, err)
	}
}

// silentPostgres listens on a local port and speaks just enough of the
// Postgres protocol to let a client connect — refusing SSL, accepting the
// startup message with no password — and then never answers anything.
func silentPostgres(t *testing.T) *net.TCPAddr {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					var n uint32
					if binary.Read(c, binary.BigEndian, &n) != nil || n < 8 {
						return
					}
					msg := make([]byte, n-4)
					if _, err := io.ReadFull(c, msg); err != nil {
						return
					}
					// SSLRequest and GSSENCRequest: "not here", then the startup.
					if code := binary.BigEndian.Uint32(msg); code == 80877103 || code == 80877104 {
						c.Write([]byte("N"))
						continue
					}
					break
				}
				// AuthenticationOk, then ReadyForQuery (idle).
				c.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 0, 'Z', 0, 0, 0, 5, 'I'})
				io.Copy(io.Discard, c)
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr)
}
