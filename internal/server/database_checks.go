package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// A database's status on the Databases page is the last attempt at
// connecting to it (database_checks, migration 046). connectDatabase records
// every attempt — a dashboard's table, a script's db`Title`, an API call, the
// console, the schema pane, the agent — and the page's Test button records
// one on demand.

// DatabaseCheck is the last recorded connection attempt: when, and the error
// it failed with (nil when it connected).
type DatabaseCheck struct {
	At    time.Time `json:"at"`
	Error *string   `json:"error"`
}

const (
	// databaseCheckThrottle: while the outcome is unchanged, a check is
	// written at most this often. A dashboard connects once per table per
	// view, and the status only needs to be roughly current.
	databaseCheckThrottle = time.Minute
	// databaseCheckWriteTimeout bounds the write, which runs detached from
	// the request so it lands even when the request has ended.
	databaseCheckWriteTimeout = 2 * time.Second
	// databaseCheckMaxError is how much of an error message is kept.
	databaseCheckMaxError = 500
)

// databaseTestTimeout bounds a test's connect and ping together: the dial's
// own ConnectTimeout (5s) does not cover the ping, and a database that
// accepts a connection and then stops answering would otherwise hold the
// test, and Test all, open for good. A var only so a test can shorten it.
var databaseTestTimeout = 10 * time.Second

// recordDatabaseCheck stores the outcome of connecting to database id,
// best-effort: a failure to record is logged, never returned. A failure that
// is the caller's own cancellation or deadline (ctx.Err() set) says nothing
// about the database and is not recorded. Unless force, the write is
// skipped while the stored outcome is the same and younger than
// databaseCheckThrottle. It answers the check as stored, or nil when nothing
// was written.
func (s *Server) recordDatabaseCheck(ctx context.Context, id int64, connErr error, force bool) *DatabaseCheck {
	if connErr != nil && ctx.Err() != nil {
		return nil
	}
	errText := checkErrorText(connErr)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), databaseCheckWriteTimeout)
	defer cancel()
	var c DatabaseCheck
	err := s.db.QueryRow(wctx, `
		INSERT INTO database_checks (database_id, checked_at, error)
		VALUES ($1, now(), $2)
		ON CONFLICT (database_id) DO UPDATE
		SET checked_at = EXCLUDED.checked_at, error = EXCLUDED.error
		WHERE $3::boolean
		   OR database_checks.error IS DISTINCT FROM EXCLUDED.error
		   OR database_checks.checked_at < EXCLUDED.checked_at - make_interval(secs => $4)
		RETURNING checked_at, error
	`, id, errText, force, databaseCheckThrottle.Seconds()).Scan(&c.At, &c.Error)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		log.Printf("database %d: recording connection check: %v", id, err)
		return nil
	}
	return &c
}

// checkErrorText is a connection error as the user sees it, cut to
// databaseCheckMaxError characters; nil for no error.
func checkErrorText(err error) *string {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if r := []rune(msg); len(r) > databaseCheckMaxError {
		msg = string(r[:databaseCheckMaxError])
	}
	return &msg
}

// databaseCheck reads the last recorded check of database id, nil when it
// has never been checked. The caller has already scoped id to its user.
func (s *Server) databaseCheck(ctx context.Context, id int64) (*DatabaseCheck, error) {
	var c DatabaseCheck
	err := s.db.QueryRow(ctx,
		`SELECT checked_at, error FROM database_checks WHERE database_id = $1`, id,
	).Scan(&c.At, &c.Error)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// testDatabase handles POST /api/databases/{id}/test: connect and ping now,
// within databaseTestTimeout, record the outcome, and answer it. A
// connection that fails or times out is still a successful test — 200 with
// ok false and the error; another user's or a missing database is a 404.
func (s *Server) testDatabase(w http.ResponseWriter, r *http.Request) {
	id, ok := idFromPath(w, r, "/api/databases/")
	if !ok {
		return
	}
	ctx := r.Context()
	row, err := s.fetchDatabase(ctx, currentUser(r).ID, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	tctx, cancel := context.WithTimeout(ctx, databaseTestTimeout)
	defer cancel()
	// Dialled without recording: a connect that worked is not the outcome
	// until the ping has, and a test cut short records nothing at all.
	conn, err := row.dial(tctx)
	if err == nil {
		if err = conn.Ping(tctx); err != nil {
			err = fmt.Errorf("could not ping %q: %w", row.Title, err)
		}
		conn.Close(tctx)
	}
	// The request itself ending is the caller giving up, which says nothing
	// about the database; only our own deadline passing is the database's
	// doing, and is recorded as the failure it is.
	if err != nil && ctx.Err() != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "test cancelled")
		return
	}
	if err != nil && tctx.Err() != nil {
		stage := "ping"
		if conn == nil {
			stage = "connect to"
		}
		err = fmt.Errorf("could not %s %q: timed out after %s", stage, row.Title, databaseTestTimeout)
	}
	// Forced: a test asked for now is the status now, whatever was recorded
	// in the last minute.
	check := s.recordDatabaseCheck(ctx, id, err, true)
	if check == nil {
		check = &DatabaseCheck{At: time.Now(), Error: checkErrorText(err)}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": err == nil, "error": check.Error, "checkedAt": check.At,
	})
}
