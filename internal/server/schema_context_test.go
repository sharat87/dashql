package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// --- index() ----------------------------------------------------------------

// TestSchemaDumpIndexFK covers the col→table arrow: a single-column FK and a
// multi-column one, both parsed from the constraint's pg_get_constraintdef
// text.
func TestSchemaDumpIndexFK(t *testing.T) {
	chats := &schemaTableBuilder{
		Schema:  "public",
		Name:    "chats",
		columns: []schemaColumn{{name: "id"}, {name: "project_id"}},
		constraints: []schemaConstraint{
			{name: "chats_project_id_fkey", def: "FOREIGN KEY (project_id) REFERENCES projects(id)"},
		},
	}
	projects := &schemaTableBuilder{
		Schema:  "public",
		Name:    "projects",
		columns: []schemaColumn{{name: "id"}},
	}
	dump := newSchemaDump(map[string]*schemaTableBuilder{"public.chats": chats, "public.projects": projects}, nil)
	got := dump.index()
	want := "chats(id, project_id→projects)\nprojects(id)\n"
	if got != want {
		t.Errorf("index = %q, want %q", got, want)
	}

	// Multi-column FK: every column in the parenthesised list maps to the
	// same target table.
	links := &schemaTableBuilder{
		Schema:  "public",
		Name:    "links",
		columns: []schemaColumn{{name: "a"}, {name: "b"}},
		constraints: []schemaConstraint{
			{name: "links_fkey", def: "FOREIGN KEY (a, b) REFERENCES public.targets(x, y)"},
		},
	}
	dump = newSchemaDump(map[string]*schemaTableBuilder{"public.links": links}, nil)
	got = dump.index()
	want = "links(a→targets, b→targets)\n"
	if got != want {
		t.Errorf("multi-column FK index = %q, want %q", got, want)
	}
}

// TestSchemaDumpIndexQualified shows a table outside public schema-qualified,
// unlike a public one which is shown bare.
func TestSchemaDumpIndexQualified(t *testing.T) {
	events := &schemaTableBuilder{Schema: "app", Name: "events", columns: []schemaColumn{{name: "id"}}}
	dump := newSchemaDump(map[string]*schemaTableBuilder{"app.events": events}, nil)
	got := dump.index()
	want := "app.events(id)\n"
	if got != want {
		t.Errorf("index = %q, want %q", got, want)
	}
}

// TestSchemaDumpIndexTriggerFunctions covers the trailing "trigger
// functions:" line, listed by name only.
func TestSchemaDumpIndexTriggerFunctions(t *testing.T) {
	users := &schemaTableBuilder{Schema: "public", Name: "users", columns: []schemaColumn{{name: "id"}}}
	fns := []schemaFunction{
		{Schema: "public", Name: "a()"},
		{Schema: "public", Name: "b()"},
	}
	dump := newSchemaDump(map[string]*schemaTableBuilder{"public.users": users}, fns)
	got := dump.index()
	want := "users(id)\ntrigger functions: a(), b()\n"
	if got != want {
		t.Errorf("index = %q, want %q", got, want)
	}
}

// TestSchemaDumpIndexEmpty is the no-tables case.
func TestSchemaDumpIndexEmpty(t *testing.T) {
	dump := newSchemaDump(nil, nil)
	if got := dump.index(); got != "(no user tables)\n" {
		t.Errorf("index = %q, want %q", got, "(no user tables)\n")
	}
}

// TestSchemaDumpIndexNamesOnly covers the mode above schemaIndexColumnsMax
// tables: a names-only listing instead of one column list per line.
func TestSchemaDumpIndexNamesOnly(t *testing.T) {
	tables := map[string]*schemaTableBuilder{}
	const n = schemaIndexColumnsMax + 1
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("t%03d", i)
		tables["public."+name] = &schemaTableBuilder{
			Schema:  "public",
			Name:    name,
			columns: []schemaColumn{{name: "id"}, {name: "col"}},
		}
	}
	dump := newSchemaDump(tables, nil)
	got := dump.index()
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != n+1 {
		t.Fatalf("expected %d lines (header + %d names), got %d:\n%s", n+1, n, len(lines), got)
	}
	if !strings.Contains(lines[0], "301 tables — names only") {
		t.Errorf("header line = %q", lines[0])
	}
	for _, l := range lines[1:] {
		if strings.ContainsAny(l, "(),") {
			t.Fatalf("names-only mode should not list columns: %q", l)
		}
	}
}

// --- fkTargets() -------------------------------------------------------------

func TestFkTargets(t *testing.T) {
	tb := &schemaTableBuilder{
		constraints: []schemaConstraint{
			{name: "t_project_id_fkey", def: "FOREIGN KEY (project_id) REFERENCES public.projects(id)"},
			{name: "t_user_fkey", def: `FOREIGN KEY ("user") REFERENCES public.users(id)`},
			{name: "t_pkey", def: "PRIMARY KEY (id)"},
		},
	}
	got := tb.fkTargets()
	want := map[string]string{"project_id": "projects", "user": "users"}
	if len(got) != len(want) {
		t.Fatalf("fkTargets = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("fkTargets[%q] = %q, want %q", k, got[k], v)
		}
	}
}

// --- tableDDL() ---------------------------------------------------------------

func TestTableDDL(t *testing.T) {
	widgets := &schemaTableBuilder{
		Schema:  "public",
		Name:    "widgets",
		columns: []schemaColumn{{name: "id", dataType: "bigint", notNull: true}},
	}
	events := &schemaTableBuilder{
		Schema:   "app",
		Name:     "events",
		columns:  []schemaColumn{{name: "id", dataType: "bigint", notNull: true}},
		triggers: []string{"CREATE TRIGGER events_touch BEFORE UPDATE ON app.events FOR EACH ROW EXECUTE FUNCTION touch()"},
	}
	fns := []schemaFunction{{Schema: "public", Name: "touch()", Def: "CREATE OR REPLACE FUNCTION touch() ..."}}
	dump := newSchemaDump(map[string]*schemaTableBuilder{"public.widgets": widgets, "app.events": events}, fns)

	// Known name, bare.
	got := dump.tableDDL([]string{"widgets"})
	if !strings.Contains(got, "CREATE TABLE public.widgets") {
		t.Errorf("known table: %s", got)
	}
	if strings.Contains(got, "touch()") {
		t.Errorf("a table with no triggers should not pull in the trigger functions: %s", got)
	}

	// Case-insensitive, bare.
	got = dump.tableDDL([]string{"Widgets"})
	if !strings.Contains(got, "CREATE TABLE public.widgets") {
		t.Errorf("case-insensitive bare match: %s", got)
	}

	// Qualified match, case-insensitive.
	got = dump.tableDDL([]string{"APP.EVENTS"})
	if !strings.Contains(got, "CREATE TABLE app.events") {
		t.Errorf("qualified case-insensitive match: %s", got)
	}
	// This table has a trigger, so its function is appended.
	if !strings.Contains(got, "CREATE OR REPLACE FUNCTION touch()") {
		t.Errorf("trigger function should be appended for a table with a trigger: %s", got)
	}

	// Unknown name.
	got = dump.tableDDL([]string{"nope"})
	want := `-- no table named "nope" (see the schema index for the names)`
	if !strings.Contains(got, want) {
		t.Errorf("unknown table = %q, want to contain %q", got, want)
	}
}

// --- toolArgStrings -----------------------------------------------------------

func TestToolArgStrings(t *testing.T) {
	call := func(argsJSON string) ChatToolCall {
		return ChatToolCall{Function: ChatFunction{Name: toolGetTableSchema, Arguments: argsJSON}}
	}

	if got := toolArgStrings(call(`{"tables":["a","b"]}`), "tables"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("array: %#v", got)
	}
	if got := toolArgStrings(call(`{"other":1}`), "tables"); got != nil {
		t.Errorf("missing key should be nil: %#v", got)
	}
	if got := toolArgStrings(call(`{"tables":["a",1,"b",null,""]}`), "tables"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("non-string/blank items should be dropped: %#v", got)
	}
}

// --- getTableSchemaTool -------------------------------------------------------

type toolParamsSchema struct {
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
}

func TestGetTableSchemaTool(t *testing.T) {
	byTitle := getTableSchemaTool(true)
	var p toolParamsSchema
	if err := json.Unmarshal(byTitle.Function.Parameters, &p); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Properties["database"]; !ok {
		t.Errorf("byTitle should declare a database property: %v", p.Properties)
	}
	if _, ok := p.Properties["tables"]; !ok {
		t.Errorf("should declare a tables property: %v", p.Properties)
	}
	if len(p.Required) != 2 || !containsStr(p.Required, "database") || !containsStr(p.Required, "tables") {
		t.Errorf("byTitle required = %v, want [database tables]", p.Required)
	}

	notByTitle := getTableSchemaTool(false)
	var p2 toolParamsSchema
	if err := json.Unmarshal(notByTitle.Function.Parameters, &p2); err != nil {
		t.Fatal(err)
	}
	if _, ok := p2.Properties["database"]; ok {
		t.Errorf("non-byTitle should not declare a database property: %v", p2.Properties)
	}
	if len(p2.Required) != 1 || p2.Required[0] != "tables" {
		t.Errorf("non-byTitle required = %v, want [tables]", p2.Required)
	}
}

func containsStr(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// --- DB-backed: what every agent's ephemeral context and get_table_schema
// actually produce against a real database -----------------------------------

// TestSchemaContextDashboardAgent checks the dashboard agent's ephemeral
// context carries the index (with FK arrows), not full DDL, and that
// executeTool's get_table_schema resolves a title to full DDL.
func TestSchemaContextDashboardAgent(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	dashID := insertTestDashboard(t, s, uid, dbID)
	ctx := context.Background()

	dash, err := s.fetchDashboard(ctx, uid, dashID)
	if err != nil {
		t.Fatal(err)
	}

	ephemeral := s.ephemeralContext(ctx, uid, dash)
	if !strings.Contains(ephemeral, "## db`"+testDBTitle+"`") {
		t.Fatalf("ephemeral should head the database by title: %s", ephemeral)
	}
	if !strings.Contains(ephemeral, "dashboards(") {
		t.Fatalf("ephemeral should index the dashboards table: %s", ephemeral)
	}
	if !strings.Contains(ephemeral, "dashboard_databases(dashboard_id→dashboards, database_id→databases)") {
		t.Fatalf("ephemeral should show the FK arrows: %s", ephemeral)
	}
	if strings.Contains(ephemeral, "CREATE TABLE") {
		t.Fatalf("ephemeral should carry the index, not full DDL: %s", ephemeral)
	}

	out, changed := s.executeTool(ctx, uid, dash, apiCall("1", toolGetTableSchema, map[string]any{
		"database": testDBTitle, "tables": []string{"dashboards"},
	}))
	if changed {
		t.Fatalf("get_table_schema should not report a change")
	}
	if !strings.Contains(out, "CREATE TABLE public.dashboards") {
		t.Fatalf("get_table_schema should return full DDL: %s", out)
	}

	out, _ = s.executeTool(ctx, uid, dash, apiCall("2", toolGetTableSchema, map[string]any{
		"database": "No Such Database", "tables": []string{"dashboards"},
	}))
	if !strings.Contains(out, "error: unknown database") {
		t.Fatalf("unknown title should error: %q", out)
	}

	out, _ = s.executeTool(ctx, uid, dash, apiCall("3", toolGetTableSchema, map[string]any{
		"database": testDBTitle, "tables": []string{},
	}))
	if out != "error: name at least one table" {
		t.Fatalf("empty tables should error: %q", out)
	}
}

// TestSchemaContextScriptAgent mirrors the dashboard agent's coverage for the
// script agent, plus the removal of the old database_schema tool.
func TestSchemaContextScriptAgent(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)
	ctx := context.Background()
	tg := &scriptTarget{s: s, userID: uid, sc: &Script{Title: "T", Schedule: "@daily"}}

	ephemeral := tg.ephemeral(ctx)
	if !strings.Contains(ephemeral, "## db`"+testDBTitle+"`") {
		t.Fatalf("ephemeral should head the database by title: %s", ephemeral)
	}
	if strings.Contains(ephemeral, "CREATE TABLE") {
		t.Fatalf("ephemeral should carry the index, not full DDL: %s", ephemeral)
	}

	out, changed := tg.execute(ctx, scriptCall("1", toolGetTableSchema, map[string]any{
		"database": testDBTitle, "tables": []string{"dashboards"},
	}))
	if changed {
		t.Fatalf("get_table_schema should not report a change")
	}
	if !strings.Contains(out, "CREATE TABLE public.dashboards") {
		t.Fatalf("get_table_schema should return full DDL: %s", out)
	}

	if out, _ := tg.execute(ctx, scriptCall("2", "database_schema", map[string]any{})); out != "error: unknown tool" {
		t.Fatalf("database_schema should be gone: %q", out)
	}
}

// TestSchemaContextAPIAgent checks the API agent's ephemeral index and its
// get_table_schema, scoped to the endpoint's one selected database (no title
// argument).
func TestSchemaContextAPIAgent(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()
	tg := &apiTarget{s: s, userID: uid, a: &Api{Name: "x", DatabaseID: &dbID}}

	ephemeral := tg.ephemeral(ctx)
	if !strings.Contains(ephemeral, "# DATABASE SCHEMA") {
		t.Fatalf("ephemeral should carry the schema section: %s", ephemeral)
	}
	if !strings.Contains(ephemeral, "dashboards(") {
		t.Fatalf("ephemeral should index the selected database's tables: %s", ephemeral)
	}
	if strings.Contains(ephemeral, "CREATE TABLE") {
		t.Fatalf("ephemeral should carry the index, not full DDL: %s", ephemeral)
	}

	out, changed := tg.execute(ctx, apiCall("1", toolGetTableSchema, map[string]any{"tables": []string{"dashboards"}}))
	if changed {
		t.Fatalf("get_table_schema should not report a change")
	}
	if !strings.Contains(out, "CREATE TABLE public.dashboards") {
		t.Fatalf("get_table_schema should return full DDL: %s", out)
	}
}

// TestSchemaContextDatabaseAgent checks the database page agent's ephemeral
// index (including FK arrows on the app's own tables) and its
// get_table_schema.
func TestSchemaContextDatabaseAgent(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()
	row, err := s.fetchDatabase(ctx, uid, dbID)
	if err != nil {
		t.Fatal(err)
	}
	tg := &databaseTarget{s: s, userID: uid, d: &row.Database}

	ephemeral := tg.ephemeral(ctx)
	if !strings.Contains(ephemeral, "dashboard_databases(dashboard_id→dashboards, database_id→databases)") {
		t.Fatalf("ephemeral should show the FK arrows: %s", ephemeral)
	}
	if strings.Contains(ephemeral, "CREATE TABLE") {
		t.Fatalf("ephemeral should carry the index, not full DDL: %s", ephemeral)
	}

	out, changed := tg.execute(ctx, apiCall("1", toolGetTableSchema, map[string]any{"tables": []string{"dashboards"}}))
	if changed {
		t.Fatalf("get_table_schema should not report a change")
	}
	if !strings.Contains(out, "CREATE TABLE public.dashboards") {
		t.Fatalf("get_table_schema should return full DDL: %s", out)
	}
}
