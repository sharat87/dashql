package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dashql/internal/jsrun"
	"dashql/migrations"
)

// TestScriptDatabaseRefs: the databases a script uses are read straight off its
// source, which is exactly why db is a tag with a literal title.
func TestScriptDatabaseRefs(t *testing.T) {
	cases := []struct {
		code string
		want []string
	}{
		{"const d = db`Local`\nawait d.query('select 1')", []string{"Local"}},
		{"db` Local `.exec('x'); db`Local`.exec('y')", []string{"Local"}},
		{"db`Prod`.query('a'); db`Analytics`.query('b'); db`Prod`.query('c')", []string{"Prod", "Analytics"}},
		{"// db`Commented` still counts, it's the same source\n", []string{"Commented"}},
		{"const x = 'Lo'; db`${x}cal`", nil},
		{"fancydb`Local`", nil},
		{"console.log('db`Local`')", []string{"Local"}}, // a string, but harmless: it only over-links
		{"no databases here", nil},
	}
	for _, c := range cases {
		got := databaseRef.titles(c.code)
		if len(got) != len(c.want) {
			t.Fatalf("%q → %v, want %v", c.code, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("%q → %v, want %v", c.code, got, c.want)
			}
		}
	}
}

// TestScriptDatabaseAccess is the end-to-end of db`Title` against a real
// Postgres: value conversion for every type a script is likely to meet,
// owner scoping, the row cap, SQL errors as thrown JS errors, the tracked
// references (scriptCount, delete rejection) and rename propagation.
func TestScriptDatabaseAccess(t *testing.T) {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Run(pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	ctx := context.Background()
	s := New(pool)

	mkUser := func(prefix string) int64 {
		t.Helper()
		seq := atomic.AddInt64(&testUserSeq, 1)
		var id int64
		if err := pool.QueryRow(ctx,
			`INSERT INTO users (email, password_hash) VALUES ($1, 'x') RETURNING id`,
			fmt.Sprintf("%s-%d-%d@dashql.local", prefix, time.Now().UnixNano(), seq)).Scan(&id); err != nil {
			t.Fatalf("create user: %v", err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, id) })
		return id
	}
	owner := mkUser("sdb")
	other := mkUser("sdb-other")

	// A database row pointing at DB_URL itself, so the script really connects.
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatalf("parse DB_URL: %v", err)
	}
	port := 5432
	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil {
			t.Fatalf("parse port: %v", err)
		}
	}
	pass, _ := u.User.Password()
	var dbID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO databases (title, host, port, database, "user", password, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		"Script DB", u.Hostname(), port, strings.TrimPrefix(u.Path, "/"),
		u.User.Username(), mustSealSecret(t, pass), owner,
	).Scan(&dbID); err != nil {
		t.Fatalf("insert database: %v", err)
	}

	// A throwaway table (not TEMP: each run gets its own connection).
	table := fmt.Sprintf("script_db_test_%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS `+table) })

	lim := jsrun.DefaultLimits
	lim.Timeout = 30 * time.Second
	run := func(userID int64, code string) jsrun.Result {
		t.Helper()
		return jsrun.Run(ctx, code, jsrun.Options{Limits: lim, DB: scriptDBProvider{s: s, userID: userID}})
	}

	// Create, insert (mixed types, bound parameters) and read back.
	code := "const d = db`Script DB`\n" + `
		await d.exec("create table ` + table + ` (" +
			"id int primary key, title text, amount numeric(10,2), ok boolean, " +
			"at timestamptz, on_day date, uid uuid, meta jsonb, tags text[], blob bytea)")
		const n = await d.exec(
			"insert into ` + table + ` values " +
			"($1, $2, $3, $4, $5, '2024-03-05'::date, '11111111-2222-3333-4444-555555555555'::uuid, $6::jsonb, ARRAY['red','green'], '\\x0102'::bytea)",
			7, "seven", 12.5, true, "2024-03-05T06:07:08Z", {k: [1, 2]})
		console.log("inserted", n)
		const rows = await d.query("select * from ` + table + ` where id = $1", 7)
		console.log("cols", Object.keys(rows[0]).join(","))
		const r = rows[0]
		console.log(r.id, r.title, r.amount, r.ok, r.at, r.on_day, r.uid)
		console.log(JSON.stringify(r.meta), JSON.stringify(r.tags), r.blob)
		console.log("null", (await d.query("select null::text as nothing"))[0].nothing === null)
	`
	res := run(owner, code)
	if res.Err != nil {
		t.Fatalf("script failed: %v\nlog:\n%s", res.Err, res.Log)
	}
	want := "inserted 1\n" +
		"cols id,title,amount,ok,at,on_day,uid,meta,tags,blob\n" +
		"7 seven 12.5 true 2024-03-05T06:07:08Z 2024-03-05 11111111-2222-3333-4444-555555555555\n" +
		`{"k":[1,2]} ["red","green"] AQI=` + "\n" +
		"null true\n"
	if res.Log != want {
		t.Fatalf("log =\n%q\nwant\n%q", res.Log, want)
	}

	// Another user's script cannot reach this database by title.
	res = run(other, "try { await db`Script DB`.query('select 1') } catch (e) { console.log(e.message) }")
	if res.Err != nil {
		t.Fatalf("other user's script failed: %v", res.Err)
	}
	if !strings.Contains(res.Log, `unknown database "Script DB"`) {
		t.Fatalf("other user should not see the database: %q", res.Log)
	}

	// The row cap is an error, never a silent truncation.
	res = run(owner, "try { await db`Script DB`.query('select generate_series(1, "+
		strconv.Itoa(scriptDBMaxRows+1)+")') } catch (e) { console.log(e.message) }")
	if res.Err != nil {
		t.Fatalf("row cap script failed: %v", res.Err)
	}
	if !strings.Contains(res.Log, "add a LIMIT") {
		t.Fatalf("row cap should be an error: %q", res.Log)
	}
	// One row under the cap still comes back whole.
	res = run(owner, "const rows = await db`Script DB`.query('select generate_series(1, "+
		strconv.Itoa(scriptDBMaxRows)+") as n'); console.log(rows.length, rows[9999].n)")
	if res.Err != nil || res.Log != fmt.Sprintf("%d %d\n", scriptDBMaxRows, scriptDBMaxRows) {
		t.Fatalf("at the cap: err=%v log=%q", res.Err, res.Log)
	}

	// A SQL error surfaces as a thrown Error carrying the Postgres message.
	res = run(owner, "try { await db`Script DB`.query('select * from no_such_table_here') } catch (e) {\n"+
		"console.log(e instanceof Error, e.message) }")
	if res.Err != nil {
		t.Fatalf("sql error script failed: %v", res.Err)
	}
	if !strings.HasPrefix(res.Log, "true ") || !strings.Contains(res.Log, "does not exist") {
		t.Fatalf("sql error should be catchable and keep its message: %q", res.Log)
	}

	// --- tracked references --------------------------------------------------

	req := func(method, path, body string, uid int64) *http.Request {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		return withTestUser(httptest.NewRequest(method, path, rdr), uid)
	}

	scriptCode := "const d = db`Script DB`\nconsole.log(await d.query('select 1'))\n"
	rec := httptest.NewRecorder()
	s.createScript(rec, req(http.MethodPost, "/api/scripts",
		`{"title":"Uses the DB","code":`+mustJSON(t, scriptCode)+`,"enabled":true}`, owner))
	if rec.Code != http.StatusOK {
		t.Fatalf("create script: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Script Script `json:"script"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created script: %v", err)
	}
	scriptID := created.Script.ID

	var linked int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM script_databases WHERE script_id = $1 AND database_id = $2`,
		scriptID, dbID).Scan(&linked); err != nil || linked != 1 {
		t.Fatalf("script_databases link: %v count=%d", err, linked)
	}

	// The databases list reports the script count.
	rec = httptest.NewRecorder()
	s.listDatabases(rec, req(http.MethodGet, "/api/databases", "", owner))
	var listed struct {
		Databases []Database `json:"databases"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode databases: %v", err)
	}
	found := false
	for _, d := range listed.Databases {
		if d.ID == dbID {
			found = true
			if d.ScriptCount != 1 {
				t.Fatalf("scriptCount = %d, want 1", d.ScriptCount)
			}
		}
	}
	if !found {
		t.Fatal("owner's database missing from the list")
	}

	// A database a script uses cannot be deleted.
	rec = httptest.NewRecorder()
	s.deleteDatabase(rec, req(http.MethodDelete, "/api/databases/"+strconv.FormatInt(dbID, 10), "", owner))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "scripts") {
		t.Fatalf("delete in-use database: %d %s", rec.Code, rec.Body.String())
	}

	// Renaming the database rewrites the tag in the scripts that use it.
	rec = httptest.NewRecorder()
	s.updateDatabase(rec, req(http.MethodPut, "/api/databases/"+strconv.FormatInt(dbID, 10),
		fmt.Sprintf(`{"title":"Renamed DB","host":%q,"port":%d,"database":%q,"user":%q,"password":%q}`,
			u.Hostname(), port, strings.TrimPrefix(u.Path, "/"), u.User.Username(), pass), owner))
	if rec.Code != http.StatusOK {
		t.Fatalf("rename database: %d %s", rec.Code, rec.Body.String())
	}
	renamed, err := s.fetchScript(ctx, owner, scriptID)
	if err != nil {
		t.Fatalf("fetch script: %v", err)
	}
	if strings.Contains(renamed.Code, "db`Script DB`") || !strings.Contains(renamed.Code, "db`Renamed DB`") {
		t.Fatalf("rename should rewrite the tag: %q", renamed.Code)
	}
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM script_databases WHERE script_id = $1 AND database_id = $2`,
		scriptID, dbID).Scan(&linked); err != nil || linked != 1 {
		t.Fatalf("link should survive a rename: %v count=%d", err, linked)
	}
	// And the renamed title is what now opens.
	res = run(owner, "console.log((await db`Renamed DB`.query('select 1 as one'))[0].one)")
	if res.Err != nil || res.Log != "1\n" {
		t.Fatalf("after rename: err=%v log=%q", res.Err, res.Log)
	}
}

func mustJSON(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
