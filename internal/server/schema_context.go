package server

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// What every agent sees of a database's schema, and how it sees more.
//
// A full DDL dump of a large database is too much to carry on every turn, so
// the agents get a compact index instead — one line per table with its
// columns and foreign-key targets, which is what writing a SELECT needs —
// and one tool, get_table_schema, that returns the full CREATE TABLE of the
// tables the model names (types, constraints, indexes, triggers) for the
// times types matter. The index and the tool are the same for the dashboard,
// script, API and database agents; only where the database comes from
// differs (a title in the call, or the one the page is about).

// schemaDump is one database's schema as loaded by loadSchema: its user
// tables (sorted by qualified name) and its trigger functions.
type schemaDump struct {
	tables []*schemaTableBuilder
	fns    []schemaFunction
}

// loadSchema reads the connected database's user tables — columns,
// constraints, indexes, triggers — and the trigger functions. System schemas
// are excluded.
func loadSchema(ctx context.Context, conn *pgx.Conn) (*schemaDump, error) {
	tables, err := schemaQueryColumns(ctx, conn)
	if err != nil {
		return nil, err
	}
	if err := schemaQueryConstraints(ctx, conn, tables); err != nil {
		return nil, err
	}
	if err := schemaQueryIndexes(ctx, conn, tables); err != nil {
		return nil, err
	}
	fns, err := schemaQueryTriggers(ctx, conn, tables)
	if err != nil {
		return nil, err
	}
	return newSchemaDump(tables, fns), nil
}

// newSchemaDump orders the catalog's tables (a map, so random) by qualified
// name — the output must be deterministic.
func newSchemaDump(tables map[string]*schemaTableBuilder, fns []schemaFunction) *schemaDump {
	d := &schemaDump{fns: fns}
	for _, tb := range tables {
		d.tables = append(d.tables, tb)
	}
	sort.Slice(d.tables, func(i, j int) bool {
		if d.tables[i].Schema != d.tables[j].Schema {
			return d.tables[i].Schema < d.tables[j].Schema
		}
		return d.tables[i].Name < d.tables[j].Name
	})
	return d
}

// fetchSchema is loadSchema for database id. The fetch is user-scoped so an
// agent only ever sees the schema of a database the owner controls.
func (s *Server) fetchSchema(ctx context.Context, userID, id int64) (*schemaDump, error) {
	conn, err := s.connectDatabase(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	return loadSchema(ctx, conn)
}

// schemaIndexColumnsMax is the table count above which the index lists table
// names only: past that even one column list per line is too much to carry
// every turn, and get_table_schema is the way to the detail.
const schemaIndexColumnsMax = 300

// displayName is the table name as SQL would write it: bare in public,
// schema-qualified elsewhere.
func (b *schemaTableBuilder) displayName() string {
	if b.Schema == "public" {
		return b.Name
	}
	return b.qualified()
}

// fkDefRe reads pg_get_constraintdef's FOREIGN KEY form:
// FOREIGN KEY (a, b) REFERENCES sch.tbl(x, y) ...
var fkDefRe = regexp.MustCompile(`^FOREIGN KEY \(([^)]+)\) REFERENCES ([^(\s]+)\(`)

// fkTargets maps each foreign-key column of a table to the table it
// references, read from the constraint definitions.
func (b *schemaTableBuilder) fkTargets() map[string]string {
	out := map[string]string{}
	for _, con := range b.constraints {
		m := fkDefRe.FindStringSubmatch(strings.TrimSpace(con.def))
		if m == nil {
			continue
		}
		target := strings.TrimPrefix(m[2], "public.")
		for _, col := range strings.Split(m[1], ",") {
			out[strings.Trim(strings.TrimSpace(col), `"`)] = target
		}
	}
	return out
}

// index renders the compact schema index: one line per table, with its
// columns and, for a foreign key, the table it points at (col→table). It is
// what an agent carries every turn.
func (d *schemaDump) index() string {
	if len(d.tables) == 0 {
		return "(no user tables)\n"
	}
	var b strings.Builder
	if len(d.tables) > schemaIndexColumnsMax {
		fmt.Fprintf(&b, "(%d tables — names only; use get_table_schema for their columns)\n", len(d.tables))
		for _, tb := range d.tables {
			b.WriteString(tb.displayName())
			b.WriteString("\n")
		}
		return b.String()
	}
	for _, tb := range d.tables {
		fks := tb.fkTargets()
		cols := make([]string, len(tb.columns))
		for i, c := range tb.columns {
			cols[i] = c.name
			if t, ok := fks[c.name]; ok {
				cols[i] += "→" + t
			}
		}
		b.WriteString(tb.displayName() + "(" + strings.Join(cols, ", ") + ")\n")
	}
	if len(d.fns) > 0 {
		names := make([]string, len(d.fns))
		for i, fn := range d.fns {
			names[i] = fn.Name
		}
		b.WriteString("trigger functions: " + strings.Join(names, ", ") + "\n")
	}
	return b.String()
}

// tableDDL renders the full DDL of the named tables (bare or
// schema-qualified names, case-insensitive), then the trigger functions if
// any of them has a trigger. A name that matches nothing is reported in
// place, so the model learns the right name from the index instead of
// guessing again.
func (d *schemaDump) tableDDL(names []string) string {
	var b strings.Builder
	withTriggers := false
	for _, name := range names {
		want := strings.ToLower(strings.TrimSpace(name))
		var found *schemaTableBuilder
		for _, tb := range d.tables {
			if strings.ToLower(tb.Name) == want || strings.ToLower(tb.qualified()) == want {
				found = tb
				break
			}
		}
		if found == nil {
			fmt.Fprintf(&b, "-- no table named %q (see the schema index for the names)\n\n", name)
			continue
		}
		b.WriteString(found.render())
		b.WriteString("\n\n")
		if len(found.triggers) > 0 {
			withTriggers = true
		}
	}
	if withTriggers {
		for _, fn := range d.fns {
			b.WriteString(fn.Def + ";\n\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// --- the agents' view --------------------------------------------------------

// toolGetTableSchema is the schema-detail tool every agent has. It reads
// nothing but catalog and changes nothing, so it needs no approval.
const toolGetTableSchema = "get_table_schema"

// getTableSchemaTool declares the tool. An agent working across the user's
// databases (dashboard, script) takes the database's title; one bound to a
// single database (API, database page) does not.
func getTableSchemaTool(byTitle bool) chatTool {
	props := `"tables":{"type":"array","items":{"type":"string"},"description":"Table names exactly as they appear in the schema index (schema-qualified when the index shows them that way)."}`
	required := `["tables"]`
	if byTitle {
		props = `"database":{"type":"string","description":"The database's title, exactly as headed in # DATABASES."},` + props
		required = `["database","tables"]`
	}
	return chatTool{Type: "function", Function: chatToolFunc{
		Name: toolGetTableSchema,
		Description: "Show the full CREATE TABLE of the named tables — column types, nullability, defaults, " +
			"constraints, indexes and triggers. The schema index you already have lists every table's columns " +
			"and foreign keys; call this when you need types (before binding $params, casting or doing " +
			"arithmetic on a column) or constraints. Name every table you need in one call.",
		Parameters: rawJSON(`{"type":"object","properties":{` + props + `},"required":` + required + `}`),
	}}
}

// getTableSchemaResult runs the tool against database id for the user: the
// tool's result string, "error: ..." when the schema can't be read.
func (s *Server) getTableSchemaResult(ctx context.Context, userID, dbID int64, tables []string) string {
	if len(tables) == 0 {
		return "error: name at least one table"
	}
	dump, err := s.fetchSchema(ctx, userID, dbID)
	if err != nil {
		return "error: " + err.Error()
	}
	return dump.tableDDL(tables)
}

// toolArgStrings reads a string-array argument of a tool call.
func toolArgStrings(call ChatToolCall, key string) []string {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return nil
	}
	raw, _ := args[key].([]any)
	var out []string
	for _, v := range raw {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// schemaIndexText is the index of database id for an agent's context, or
// the reason it couldn't be read.
func (s *Server) schemaIndexText(ctx context.Context, userID, dbID int64) string {
	dump, err := s.fetchSchema(ctx, userID, dbID)
	if err != nil {
		return "Schema lookup failed: " + err.Error() + "\n"
	}
	return dump.index()
}

// schemaIndexGuide is the one-paragraph explanation of the index that every
// agent's context carries above it.
const schemaIndexGuide = "Each line is a table with its columns; col→table marks a foreign key to that table. " +
	"Column types are not shown — call get_table_schema for the full DDL of the tables you use when types, " +
	"constraints or indexes matter. Never invent a table or column that isn't listed.\n"
