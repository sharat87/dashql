package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"dashql/internal/jsrun"
)

// The bridge between a sandboxed script and the owner's configured databases.
// A script never holds a credential: it names a database by title (db`Local`)
// and this provider resolves that title, owner-scoped, to a connection.

const (
	// scriptDBStatementTimeout caps one query/exec. A script's own run
	// timeout is much longer, so without this a single wedged statement
	// would eat the whole run.
	scriptDBStatementTimeout = 30 * time.Second
	// scriptDBMaxRows caps what one query may return. Exceeding it is an
	// error, not a silent truncation — a script must never quietly act on
	// half its data.
	scriptDBMaxRows = 10000
)

// scriptDBProvider gives one script run access to one user's databases.
type scriptDBProvider struct {
	s      *Server
	userID int64
}

// Open resolves a database title to a live connection. The lookup is scoped to
// the script's owner, so a title only ever reaches a database that user
// configured.
func (p scriptDBProvider) Open(ctx context.Context, name string) (jsrun.DBHandle, error) {
	id, err := p.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	conn, err := p.s.connectDatabase(ctx, p.userID, id)
	if err != nil {
		return nil, err
	}
	return &scriptDB{conn: conn}, nil
}

// databaseTitleError is a title that names none (or several) of the user's
// databases. It is the user's code to fix, so handlers surface it as a 400.
type databaseTitleError struct{ msg string }

func (e *databaseTitleError) Error() string { return e.msg }

// resolve turns a db`Title` into the one database id it names, or a
// databaseTitleError saying why it can't.
func (p scriptDBProvider) resolve(ctx context.Context, name string) (int64, error) {
	name = strings.TrimSpace(name)
	ids, err := p.idsByTitle(ctx, name)
	if err != nil {
		return 0, err
	}
	switch len(ids) {
	case 1:
		return ids[0], nil
	case 0:
		titles, err := p.titles(ctx)
		if err != nil {
			return 0, err
		}
		if len(titles) == 0 {
			return 0, &databaseTitleError{fmt.Sprintf("unknown database %q (you have no databases configured)", name)}
		}
		return 0, &databaseTitleError{fmt.Sprintf("unknown database %q (configured: %s)", name, strings.Join(titles, ", "))}
	default:
		return 0, &databaseTitleError{fmt.Sprintf("ambiguous database %q: %d of your databases have that title", name, len(ids))}
	}
}

func (p scriptDBProvider) idsByTitle(ctx context.Context, title string) ([]int64, error) {
	rows, err := p.s.db.Query(ctx,
		`SELECT id FROM databases WHERE user_id = $1 AND title = $2 ORDER BY id`, p.userID, title)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (p scriptDBProvider) titles(ctx context.Context) ([]string, error) {
	rows, err := p.s.db.Query(ctx,
		`SELECT title FROM databases WHERE user_id = $1 ORDER BY title`, p.userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// scriptDB is one open connection handed to the sandbox. Read-write on
// purpose: a script is the owner's own code against the owner's own database.
type scriptDB struct {
	conn *pgx.Conn
}

func (d *scriptDB) Query(ctx context.Context, sql string, args ...any) ([]string, [][]any, error) {
	ctx, cancel := context.WithTimeout(ctx, scriptDBStatementTimeout)
	defer cancel()

	rows, err := d.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	fds := rows.FieldDescriptions()
	cols := make([]string, len(fds))
	for i, f := range fds {
		cols[i] = f.Name
	}
	out := [][]any{}
	for rows.Next() {
		if len(out) == scriptDBMaxRows {
			return nil, nil, fmt.Errorf("query returned more than %d rows; add a LIMIT (or aggregate in SQL)", scriptDBMaxRows)
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, nil, err
		}
		row := make([]any, len(vals))
		for i, v := range vals {
			oid := uint32(0)
			if i < len(fds) {
				oid = fds[i].DataTypeOID
			}
			jv, err := scriptDBValue(v, oid)
			if err != nil {
				return nil, nil, fmt.Errorf("column %q: %w", cols[i], err)
			}
			row[i] = jv
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return cols, out, nil
}

func (d *scriptDB) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, scriptDBStatementTimeout)
	defer cancel()
	tag, err := d.conn.Exec(ctx, sql, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (d *scriptDB) Close() {
	// The run's context may already be cancelled (timeout); closing must
	// still happen, so it gets its own short-lived one.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = d.conn.Close(ctx)
}

// scriptDBValue turns one pgx value into something JSON-natural that goja can
// hand to a script:
//
//	text/varchar/enum → string          bool → boolean
//	int2/4/8          → number          float4/8 → number
//	numeric           → number, or its exact string form when a float64
//	                    can't represent it (NaN/±Inf/out of range)
//	timestamptz/timestamp → ISO-8601 UTC (RFC3339Nano)
//	date              → "2006-01-02"    time → "15:04:05.999999"
//	uuid              → its canonical string (pgx decodes it as [16]byte)
//	bytea             → base64 string   json/jsonb → decoded nested values
//	arrays            → JS arrays (elements converted the same way)
//	NULL              → null
//
// Anything else falls back to a JSON round-trip, which is how the odd type
// (interval, range, …) still arrives as data rather than a Go struct.
func scriptDBValue(v any, oid uint32) (any, error) {
	return convertScriptDBValue(v, oid == pgtype.DateOID || oid == pgtype.DateArrayOID)
}

func convertScriptDBValue(v any, isDate bool) (any, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string, bool, int64, float64:
		return t, nil
	case int16:
		return int64(t), nil
	case int32:
		return int64(t), nil
	case int:
		return int64(t), nil
	case uint32:
		return int64(t), nil
	case float32:
		return float64(t), nil
	case time.Time:
		if isDate {
			return t.Format("2006-01-02"), nil
		}
		return t.UTC().Format(time.RFC3339Nano), nil
	case [16]byte:
		return uuidString(t), nil
	case []byte:
		return base64.StdEncoding.EncodeToString(t), nil
	case pgtype.Numeric:
		return numericValue(t)
	case pgtype.Time:
		if !t.Valid {
			return nil, nil
		}
		return time.Unix(0, 0).UTC().Add(time.Duration(t.Microseconds) * time.Microsecond).Format("15:04:05.999999"), nil
	case pgtype.InfinityModifier:
		return t.String(), nil
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			c, err := convertScriptDBValue(e, isDate)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	case map[string]any:
		// Already decoded json/jsonb: JSON-natural by construction.
		return t, nil
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return nil, fmt.Errorf("cannot convert %T for a script: %w", t, err)
		}
		var out any
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, fmt.Errorf("cannot convert %T for a script: %w", t, err)
		}
		return out, nil
	}
}

// numericValue prefers a JS number; a numeric a float64 cannot hold (NaN,
// ±Infinity, or out of range) comes through as its exact decimal string
// rather than a wrong number.
func numericValue(n pgtype.Numeric) (any, error) {
	if !n.Valid {
		return nil, nil
	}
	f, err := n.Float64Value()
	if err == nil && f.Valid && !isNonFinite(f.Float64) {
		return f.Float64, nil
	}
	text, err := n.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return strings.Trim(string(text), `"`), nil
}

func isNonFinite(f float64) bool {
	return f != f || f > 1.7976931348623157e308 || f < -1.7976931348623157e308
}

func uuidString(b [16]byte) string {
	var sb strings.Builder
	const hex = "0123456789abcdef"
	for i, c := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			sb.WriteByte('-')
		}
		sb.WriteByte(hex[c>>4])
		sb.WriteByte(hex[c&0x0f])
	}
	return sb.String()
}

// --- which databases a script or dashboard uses ------------------------------

// dbRefRe matches a db`Title` tag in script or dashboard source. The tag form
// exists precisely so this regexp is enough: a title is always a literal, so
// the databases the code uses are readable from it without running it.
var dbRefRe = regexp.MustCompile("\\bdb`([^`$]+)`")

// codeDatabaseRefs returns the database titles a piece of code references,
// trimmed, deduped, in the order they first appear.
func codeDatabaseRefs(code string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range dbRefRe.FindAllStringSubmatch(code, -1) {
		title := strings.TrimSpace(m[1])
		if title == "" || seen[title] {
			continue
		}
		seen[title] = true
		out = append(out, title)
	}
	return out
}

// pgExec is the shared subset of *pgxpool.Pool and pgx.Tx, so a caller may
// sync inside its own transaction or on the pool.
type pgExec interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// dbLink names a table that links code rows to the databases they name:
// script_databases for scripts, dashboard_databases for dashboards. Both have
// the same two columns, so the sync and rename below are written once.
type dbLink struct {
	codeTable string // scripts / dashboards — has id, user_id, code
	linkTable string // script_databases / dashboard_databases
	ownerCol  string // the link's column naming the code row
}

var (
	scriptDBLink    = dbLink{codeTable: "scripts", linkTable: "script_databases", ownerCol: "script_id"}
	dashboardDBLink = dbLink{codeTable: "dashboards", linkTable: "dashboard_databases", ownerCol: "dashboard_id"}
)

// syncScriptDatabases rewrites the script_databases rows for a script from its
// code. Titles that don't resolve to one of the user's databases are skipped:
// they're a runtime error when the script runs, not a reason to refuse a save.
func syncScriptDatabases(ctx context.Context, q pgExec, userID, scriptID int64, code string) error {
	return syncCodeDatabases(ctx, q, scriptDBLink, userID, scriptID, code)
}

// syncDashboardDatabases is syncScriptDatabases for a dashboard. A dashboard's
// save already verified that the widget's database resolves; any other title
// the code mentions is skipped just as for scripts.
func syncDashboardDatabases(ctx context.Context, q pgExec, userID, dashboardID int64, code string) error {
	return syncCodeDatabases(ctx, q, dashboardDBLink, userID, dashboardID, code)
}

func syncCodeDatabases(ctx context.Context, q pgExec, link dbLink, userID, ownerID int64, code string) error {
	titles := codeDatabaseRefs(code)
	var ids []int64
	if len(titles) > 0 {
		rows, err := q.Query(ctx,
			`SELECT id FROM databases WHERE user_id = $1 AND title = ANY($2)`, userID, titles)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		// Closed before the writes below: on a transaction they share one
		// connection, which an open result set would still own.
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if _, err := q.Exec(ctx, `DELETE FROM `+link.linkTable+` WHERE `+link.ownerCol+` = $1`, ownerID); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := q.Exec(ctx,
			`INSERT INTO `+link.linkTable+` (`+link.ownerCol+`, database_id) VALUES ($1, $2)
			 ON CONFLICT DO NOTHING`, ownerID, id); err != nil {
			return err
		}
	}
	return nil
}

// dashboardDBProvider is scriptDBProvider for a dashboard evaluation:
// the same owner-scoped title resolution, but the handle is read-only — a
// dashboard runs on every view, so its code must not be able to write.
// Postgres enforces it (default_transaction_read_only on the session), and
// exec is refused outright.
type dashboardDBProvider struct {
	s      *Server
	userID int64
}

func (p dashboardDBProvider) Open(ctx context.Context, name string) (jsrun.DBHandle, error) {
	h, err := scriptDBProvider{s: p.s, userID: p.userID}.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	sdb := h.(*scriptDB)
	if _, err := sdb.conn.Exec(ctx, `SET default_transaction_read_only = on`); err != nil {
		h.Close()
		return nil, err
	}
	return readOnlyDB{sdb}, nil
}

// readOnlyDB refuses exec; query passes through (the session is already
// read-only, so even a sneaky writing "query" fails in Postgres).
type readOnlyDB struct {
	*scriptDB
}

func (d readOnlyDB) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	return 0, fmt.Errorf("dashboards are read-only: exec is not available (use a script for writes)")
}

// scriptOptions is what a script runs with: the sandbox limits, database
// access as its owner, and $storage. Every place that runs a script goes
// through here, so a run can never end up with someone else's databases — or
// with none. scriptID > 0 binds $storage to that script's keys in the table;
// scriptID == 0 (unsaved code: the in-editor test, a verify/edit run) gets an
// in-memory store so the surface still matches a real run without persisting.
func (s *Server) scriptOptions(userID, scriptID int64, lim jsrun.Limits, event *jsrun.Event) jsrun.Options {
	var storage jsrun.StorageProvider
	if scriptID > 0 {
		storage = scriptStorageProvider{s: s, scriptID: scriptID}
	} else {
		storage = newMemoryStorageProvider()
	}
	return jsrun.Options{Limits: lim, DB: scriptDBProvider{s: s, userID: userID}, Storage: storage, Event: event}
}

// renameDatabaseInCode rewrites the db`Old` tag to db`New` in every script
// and dashboard of this user that uses this database. It runs inside the same
// transaction as the title change, so a rename is atomic across the config and
// the code.
func renameDatabaseInCode(ctx context.Context, q pgExec, userID, databaseID int64, oldTitle, newTitle string) error {
	for _, link := range []dbLink{scriptDBLink, dashboardDBLink} {
		if err := renameDatabaseInLinked(ctx, q, link, userID, databaseID, oldTitle, newTitle); err != nil {
			return err
		}
	}
	return nil
}

func renameDatabaseInLinked(ctx context.Context, q pgExec, link dbLink, userID, databaseID int64, oldTitle, newTitle string) error {
	rows, err := q.Query(ctx, `
		SELECT sc.id, sc.code FROM `+link.codeTable+` sc
		JOIN `+link.linkTable+` sd ON sd.`+link.ownerCol+` = sc.id
		WHERE sd.database_id = $1 AND sc.user_id = $2
	`, databaseID, userID)
	if err != nil {
		return err
	}
	type scriptCode struct {
		id   int64
		code string
	}
	var found []scriptCode
	for rows.Next() {
		var sc scriptCode
		if err := rows.Scan(&sc.id, &sc.code); err != nil {
			rows.Close()
			return err
		}
		found = append(found, sc)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	oldTag, newTag := "db`"+oldTitle+"`", "db`"+newTitle+"`"
	for _, sc := range found {
		updated := strings.ReplaceAll(sc.code, oldTag, newTag)
		if updated == sc.code {
			continue
		}
		if _, err := q.Exec(ctx, `UPDATE `+link.codeTable+` SET code = $1 WHERE id = $2`, updated, sc.id); err != nil {
			return err
		}
	}
	return nil
}
