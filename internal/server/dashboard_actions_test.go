package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestEditFields(t *testing.T) {
	cases := []struct {
		sql  string
		want []string
	}{
		{"", nil},
		{"UPDATE t SET a = $a, b = $b WHERE id = $id", []string{"a", "b"}},
		{"update t set a = $a where id = $id and a = $a", []string{"a"}},
		{"UPDATE t SET nowhere = $nowhere WHERE id = $id", []string{"nowhere"}},
	}
	for _, c := range cases {
		if got := editFields(c.sql); !reflect.DeepEqual(got, c.want) {
			t.Errorf("editFields(%q) = %v, want %v", c.sql, got, c.want)
		}
	}
}

func TestValidateTableActions(t *testing.T) {
	cases := []struct {
		w    dashboardWidget
		want string // "" for valid
	}{
		{dashboardWidget{Delete: "DELETE FROM t WHERE id = $id"}, ""},
		{dashboardWidget{Delete: "UPDATE t SET gone = true WHERE id = $id"}, ""},
		{dashboardWidget{Delete: "SELECT 1"}, "one INSERT, UPDATE or DELETE"},
		{dashboardWidget{Delete: "DELETE FROM t"}, "name its row"},
		{dashboardWidget{Update: "UPDATE t SET a = $a WHERE id = $id"}, ""},
		{dashboardWidget{Update: "UPDATE t SET a = 1 WHERE id = $id"}, "at least one $column"},
		{dashboardWidget{Update: "UPDATE t SET a = $a"}, "after WHERE"},
		{dashboardWidget{Buttons: []tableButton{{"Mark as paid", "UPDATE t SET paid = true WHERE id = $id"}}}, ""},
		{dashboardWidget{Buttons: []tableButton{{"Archive", "SELECT $id"}}}, "one INSERT, UPDATE or DELETE"},
		{dashboardWidget{Buttons: []tableButton{{"Archive all", "UPDATE t SET archived = true"}}}, "name its row"},
		{dashboardWidget{Buttons: []tableButton{{" Archive", "UPDATE t SET a = 1 WHERE id = $id"}}}, "without leading or trailing spaces"},
		{dashboardWidget{Buttons: []tableButton{{strings.Repeat("x", 41), "UPDATE t SET a = 1 WHERE id = $id"}}}, "at most 40"},
	}
	for _, c := range cases {
		err := validateTableActions(c.w)
		if c.want == "" {
			if err != nil {
				t.Errorf("%+v: %v, want valid", c.w, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want an error mentioning %q", c.w, err, c.want)
		}
	}
}

// TestDashboardActions drives a table with delete and update actions end to
// end: the save verifies the action $names are result columns, the evaluated
// layout carries the edit fields, update and bulk delete change exactly the
// rows sent, and a row that matches nothing rolls the whole action back with
// a 409. DB-backed.
func TestDashboardActions(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()

	table := "dashboard_actions_test_tmp"
	if _, err := s.db.Exec(ctx, `DROP TABLE IF EXISTS `+table); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if _, err := s.db.Exec(ctx, `CREATE TABLE `+table+` (id bigint PRIMARY KEY, content text)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DROP TABLE IF EXISTS `+table) })
	if _, err := s.db.Exec(ctx, `INSERT INTO `+table+` VALUES (1, 'a'), (2, 'b'), (3, 'c'), (9007199254740993, 'big')`); err != nil {
		t.Fatalf("insert: %v", err)
	}

	create := func(actions string) *httptest.ResponseRecorder {
		code := fmt.Sprintf("function main() {\n  return sqlToTable(db`%s`, `SELECT id, content FROM %s ORDER BY id`, {actions: %s})\n}", testDBTitle, table, actions)
		cj, _ := json.Marshal(code)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(`{"title":"Actions","description":"","code":`+string(cj)+`}`))
		s.createDashboard(rec, withTestUser(req, uid))
		return rec
	}

	// An action $name the SELECT does not return fails the save.
	if rec := create("{delete: `DELETE FROM " + table + " WHERE id = $nope`}"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not a column") {
		t.Fatalf("create with a bad $name: %d %s, want 400 mentioning \"not a column\"", rec.Code, rec.Body.String())
	}

	rec := create("{delete: `DELETE FROM " + table + " WHERE id = $id`, update: `UPDATE " + table + " SET content = $content WHERE id = $id`, " +
		"\"Shout\": `UPDATE " + table + " SET content = upper(content) WHERE id = $id`}")
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Dashboard Dashboard `json:"dashboard"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	id := created.Dashboard.ID
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, `DELETE FROM dashboards WHERE id = $1`, id) })
	idStr := strconv.FormatInt(id, 10)

	d, err := s.fetchEvaluatedDashboard(ctx, teamOf(uid), id)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got := d.Widgets[0].Edit; !reflect.DeepEqual(got, []string{"content"}) {
		t.Fatalf("edit = %v, want [content]", got)
	}
	// The page gets the buttons' labels, never their SQL.
	page, _ := json.Marshal(d.Widgets[0])
	if !strings.Contains(string(page), `"buttons":["Shout"]`) || strings.Contains(string(page), "upper(") {
		t.Fatalf("widget as the page gets it: %s", page)
	}

	// Every call names the table by its id; body is the rest of the object.
	act := func(body string) *httptest.ResponseRecorder {
		body = `{"widget":"` + d.Widgets[0].ID + `",` + body[1:]
		rec := httptest.NewRecorder()
		s.dashboardAction(rec, withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards/"+idStr+"/action", strings.NewReader(body)), uid))
		return rec
	}
	contents := func() string {
		var out string
		if err := s.db.QueryRow(ctx, `SELECT string_agg(id || '=' || content, ',' ORDER BY id) FROM `+table).Scan(&out); err != nil {
			t.Fatalf("read back: %v", err)
		}
		return out
	}

	if rec := act(`{"action":"update","rows":[{"id":2,"content":"B"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	// A key past 2^53 binds with its exact digits.
	if rec := act(`{"action":"update","rows":[{"id":9007199254740993,"content":"BIG"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("update big id: %d %s", rec.Code, rec.Body.String())
	}
	// Row 2 is gone already: the whole delete rolls back, row 1 included.
	if rec := act(`{"action":"delete","rows":[{"id":1},{"id":42}]}`); rec.Code != http.StatusConflict {
		t.Fatalf("delete with a missing row: %d %s, want 409", rec.Code, rec.Body.String())
	}
	if rec := act(`{"action":"delete","rows":[{"id":1,"content":"a"},{"id":3,"content":"c"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if got, want := contents(), "2=B,9007199254740993=BIG"; got != want {
		t.Fatalf("table = %s, want %s", got, want)
	}
	// A button runs on every row sent, with nothing typed.
	if _, err := s.db.Exec(ctx, `UPDATE `+table+` SET content = lower(content)`); err != nil {
		t.Fatal(err)
	}
	if rec := act(`{"action":"Shout","rows":[{"id":2},{"id":9007199254740993}]}`); rec.Code != http.StatusOK {
		t.Fatalf("button: %d %s", rec.Code, rec.Body.String())
	}
	if got, want := contents(), "2=B,9007199254740993=BIG"; got != want {
		t.Fatalf("after the button, table = %s, want %s", got, want)
	}

	if rec := act(`{"action":"update","rows":[{"id":2},{"id":3}]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("update of two rows: %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := act(`{"action":"archive","rows":[{"id":2}]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown action: %d %s, want 400", rec.Code, rec.Body.String())
	}
}

// TestSqlToTableOptions pins the third argument's shape: actions nest under
// `actions`, and the flat {delete, update} form (or any other unknown option)
// is refused by name rather than silently ignored. DB-backed.
func TestSqlToTableOptions(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	eval := func(options string) error {
		code := "function main() {\n  return sqlToTable(db`" + testDBTitle + "`, `SELECT 1 AS id`, " + options + ")\n}"
		_, err := s.evalDashboard(context.Background(), teamOf(uid), code)
		return err
	}
	if err := eval("{actions: {delete: `DELETE FROM t WHERE id = $id`}}"); err != nil {
		t.Fatalf("nested actions: %v", err)
	}
	if err := eval("{}"); err != nil {
		t.Fatalf("empty options: %v", err)
	}
	for options, want := range map[string]string{
		"{delete: `DELETE FROM t WHERE id = $id`}":   `unknown option "delete"`,
		"{actions: {archive: `UPDATE t SET a = 1`}}": "name its row",
		"{actions: []}":                              "actions must be an object",
		"`DELETE FROM t WHERE id = $id`":             "options must be an object",
		"{actions: {update: `UPDATE t SET a = $a`}}": "after WHERE",
		"{actions: {delete: ``}}":                    `actions["delete"] must be a non-empty SQL string`,
	} {
		if err := eval(options); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("options %s: %v, want an error mentioning %q", options, err, want)
		}
	}
}
