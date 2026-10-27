package server

import (
	"context"
	"encoding/json"
	"errors"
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
// with the error — and the list shows that error. Another user's database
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

	if code, _ := test(uid+1_000_000, good); code != http.StatusNotFound {
		t.Fatalf("another user's database should be 404, got %d", code)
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

	conn, err := s.connectDatabase(ctx, uid, id)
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
	row, err := s.fetchDatabase(context.Background(), uid, id)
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
