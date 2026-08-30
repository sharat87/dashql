package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var errInvalidSchemaSpec = fmt.Errorf("invalid schema spec")

// schemaRequest is the payload for POST /api/databases/schema. It accepts
// either a saved database id (whose stored connection, including its
// password, is used) or an explicit connection spec, or both — any spec fields
// present are overlaid onto the stored config. This lets the schema panel show
// the schema for both a stored database (edit mode) and a connection the user
// is still typing in (create mode).
type schemaRequest struct {
	DatabaseID int64  `json:"databaseId,omitempty"`
	Host       string `json:"host,omitempty"`
	Port       int    `json:"port,omitempty"`
	Database   string `json:"database,omitempty"`
	User       string `json:"user,omitempty"`
	Password   string `json:"password,omitempty"`
}

// resolveSpec resolves the connection to use for a schema request: the stored
// row when a database id is given (scoped to the owning user), then any spec
// fields overlaid on top. A blank password means "keep the stored one".
func (s *Server) resolveSchemaSpec(ctx context.Context, userID int64, req *schemaRequest) (*databaseSpec, error) {
	spec := &databaseSpec{}
	if req.DatabaseID > 0 {
		row, err := s.fetchDatabase(ctx, userID, req.DatabaseID)
		if err != nil {
			return nil, err
		}
		spec.Host = row.Host
		spec.Port = row.Port
		spec.Database = row.Database.Database
		spec.User = row.User
		spec.Password = row.Password
	}
	if req.Host != "" {
		spec.Host = req.Host
	}
	if req.Port > 0 {
		spec.Port = req.Port
	}
	if req.Database != "" {
		spec.Database = req.Database
	}
	if req.User != "" {
		spec.User = req.User
	}
	if req.Password != "" {
		spec.Password = req.Password
	}
	if spec.Database == "" {
		return nil, errInvalidSchemaSpec
	}
	return spec, nil
}

// schemaTable is one entry of the schema dump: a table's reconstructed DDL
// (CREATE TABLE, then its non-constraint indexes and its triggers), or — Kind
// "function" — the definition of a function some trigger executes, so a
// reader of the dump sees what a trigger actually does.
type schemaTable struct {
	Kind   string `json:"kind"` // "table" or "function"
	Schema string `json:"schema"`
	Name   string `json:"name"`
	DDL    string `json:"ddl"`
}

// schemaColumn is one column's metadata, collected during the dump.
type schemaColumn struct {
	name        string
	dataType    string
	notNull     bool
	identity    string // "", "a" (always), or "d" (by default)
	defaultExpr string
}

// schemaConstraint is one table-level constraint (PK / UNIQUE / FK / CHECK).
type schemaConstraint struct {
	name string
	def  string // full constraint definition from pg_get_constraintdef
}

// schemaTable is built up from catalog rows, keyed by fully-qualified name.
type schemaTableBuilder struct {
	Schema      string
	Name        string
	columns     []schemaColumn
	constraints []schemaConstraint
	indexes     []string // CREATE INDEX statements, from pg_get_indexdef
	triggers    []string // CREATE TRIGGER statements, from pg_get_triggerdef
}

// schemaFunction is one trigger function's full definition
// (pg_get_functiondef), keyed by its qualified signature.
type schemaFunction struct {
	Schema string
	Name   string // e.g. update_updated_at()
	Def    string
}

func (b *schemaTableBuilder) qualified() string {
	return b.Schema + "." + b.Name
}

// schemaQueryColumns fetches column metadata for every user table.
func schemaQueryColumns(ctx context.Context, conn *pgx.Conn) (map[string]*schemaTableBuilder, error) {
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname, a.attname,
		       format_type(a.atttypid, a.atttypmod) AS data_type,
		       a.attnotnull, a.attidentity,
		       pg_get_expr(ad.adbin, ad.adrelid) AS default_expr
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid
		LEFT JOIN pg_attrdef ad ON ad.adrelid = c.oid AND ad.adnum = a.attnum
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND c.relkind = 'r'
		  AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY n.nspname, c.relname, a.attnum
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tables := map[string]*schemaTableBuilder{}
	for rows.Next() {
		var sch, rel, att, dataType string
		var notNull bool
		var identity string
		var defaultExpr *string
		if err := rows.Scan(&sch, &rel, &att, &dataType, &notNull, &identity, &defaultExpr); err != nil {
			return nil, err
		}
		key := sch + "." + rel
		tb := tables[key]
		if tb == nil {
			tb = &schemaTableBuilder{Schema: sch, Name: rel}
			tables[key] = tb
		}
		dflt := ""
		if defaultExpr != nil {
			dflt = *defaultExpr
		}
		tb.columns = append(tb.columns, schemaColumn{
			name: att, dataType: dataType, notNull: notNull,
			identity: identity, defaultExpr: dflt,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tables, nil
}

// schemaQueryConstraints fetches table-level constraints for every user table.
func schemaQueryConstraints(ctx context.Context, conn *pgx.Conn, tables map[string]*schemaTableBuilder) error {
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname, con.conname,
		       pg_get_constraintdef(con.oid) AS def
		FROM pg_constraint con
		JOIN pg_class c ON c.oid = con.conrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND c.relkind = 'r'
		  AND con.contype IN ('p', 'u', 'f', 'c')
		ORDER BY n.nspname, c.relname, con.conname
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var sch, rel, conName, def string
		if err := rows.Scan(&sch, &rel, &conName, &def); err != nil {
			return err
		}
		key := sch + "." + rel
		tb := tables[key]
		if tb == nil {
			continue
		}
		tb.constraints = append(tb.constraints, schemaConstraint{name: conName, def: def})
	}
	return rows.Err()
}

// schemaQueryIndexes fetches every index on a user table that is not backing
// a constraint (primary keys and unique constraints are already rendered as
// constraints), as ready-to-run CREATE INDEX statements.
func schemaQueryIndexes(ctx context.Context, conn *pgx.Conn, tables map[string]*schemaTableBuilder) error {
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname, pg_get_indexdef(i.indexrelid)
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indrelid
		JOIN pg_class ic ON ic.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_constraint con ON con.conindid = i.indexrelid AND con.contype IN ('p', 'u', 'x')
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND c.relkind = 'r'
		  AND con.oid IS NULL
		ORDER BY n.nspname, c.relname, ic.relname
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var sch, rel, def string
		if err := rows.Scan(&sch, &rel, &def); err != nil {
			return err
		}
		if tb := tables[sch+"."+rel]; tb != nil {
			tb.indexes = append(tb.indexes, def)
		}
	}
	return rows.Err()
}

// schemaQueryTriggers fetches every user-defined trigger on a user table as a
// CREATE TRIGGER statement, and returns the definitions of the functions those
// triggers execute (each once, sorted) so the dump shows what a trigger does.
func schemaQueryTriggers(ctx context.Context, conn *pgx.Conn, tables map[string]*schemaTableBuilder) ([]schemaFunction, error) {
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname, pg_get_triggerdef(t.oid),
		       pn.nspname, p.proname || '()', pg_get_functiondef(p.oid)
		FROM pg_trigger t
		JOIN pg_class c ON c.oid = t.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_proc p ON p.oid = t.tgfoid
		JOIN pg_namespace pn ON pn.oid = p.pronamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND c.relkind = 'r'
		  AND NOT t.tgisinternal
		ORDER BY n.nspname, c.relname, t.tgname
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seen := map[string]bool{}
	var fns []schemaFunction
	for rows.Next() {
		var sch, rel, def, fnSchema, fnName string
		var fnDef *string // NULL for a function whose body can't be shown (e.g. C)
		if err := rows.Scan(&sch, &rel, &def, &fnSchema, &fnName, &fnDef); err != nil {
			return nil, err
		}
		if tb := tables[sch+"."+rel]; tb != nil {
			tb.triggers = append(tb.triggers, def)
		}
		key := fnSchema + "." + fnName
		if fnDef == nil || seen[key] {
			continue
		}
		seen[key] = true
		fns = append(fns, schemaFunction{Schema: fnSchema, Name: fnName, Def: *fnDef})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(fns, func(i, j int) bool {
		if fns[i].Schema != fns[j].Schema {
			return fns[i].Schema < fns[j].Schema
		}
		return fns[i].Name < fns[j].Name
	})
	return fns, nil
}

// renderColumn produces the inline declaration for one column, e.g.
// `  id integer NOT NULL GENERATED ALWAYS AS IDENTITY`.
func renderColumn(c schemaColumn) string {
	var b strings.Builder
	b.WriteString(c.name)
	b.WriteString(" " + c.dataType)
	if c.notNull {
		b.WriteString(" NOT NULL")
	}
	switch c.identity {
	case "a":
		b.WriteString(" GENERATED ALWAYS AS IDENTITY")
	case "d":
		b.WriteString(" GENERATED BY DEFAULT AS IDENTITY")
	default:
		if c.defaultExpr != "" {
			b.WriteString(" DEFAULT " + c.defaultExpr)
		}
	}
	return b.String()
}

// render creates the full formatted CREATE TABLE statement for a table.
func (b *schemaTableBuilder) render() string {
	var sb strings.Builder
	sb.WriteString("CREATE TABLE ")
	sb.WriteString(b.qualified())
	sb.WriteString(" (\n")

	lines := []string{}
	for _, c := range b.columns {
		lines = append(lines, "    "+renderColumn(c))
	}
	for _, con := range b.constraints {
		def := con.def
		// pg_get_constraintdef already yields e.g. "PRIMARY KEY (id)". Strip any
		// leading "PRIMARY KEY "/"UNIQUE "/etc. so we emit "CONSTRAINT name <def>" cleanly.
		def = strings.TrimSpace(def)
		lines = append(lines, "    CONSTRAINT "+con.name+" "+def)
	}

	sb.WriteString(strings.Join(lines, ",\n"))
	sb.WriteString("\n);")
	for _, stmt := range append(append([]string{}, b.indexes...), b.triggers...) {
		sb.WriteString("\n\n" + stmt + ";")
	}
	return sb.String()
}

// renderSchema builds the ordered dump: every table's DDL (sorted by
// qualified name), then every trigger function's definition.
func renderSchema(tables map[string]*schemaTableBuilder, fns []schemaFunction) []schemaTable {
	out := []schemaTable{}
	for _, tb := range tables {
		out = append(out, schemaTable{
			Kind:   "table",
			Schema: tb.Schema,
			Name:   tb.Name,
			DDL:    tb.render(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Schema != out[j].Schema {
			return out[i].Schema < out[j].Schema
		}
		return out[i].Name < out[j].Name
	})
	for _, fn := range fns {
		out = append(out, schemaTable{Kind: "function", Schema: fn.Schema, Name: fn.Name, DDL: fn.Def + ";"})
	}
	return out
}

// dumpSchema reads the user tables of the connected database — columns,
// constraints, indexes, triggers — and the trigger functions, rendered as DDL.
// System schemas are excluded.
func dumpSchema(ctx context.Context, conn *pgx.Conn) ([]schemaTable, error) {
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
	return renderSchema(tables, fns), nil
}

// handleSchema handles POST /api/databases/schema. It connects to the
// resolved target database and returns its schema dump (see dumpSchema).
func (s *Server) handleSchema(w http.ResponseWriter, r *http.Request) {
	var req schemaRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	if req.DatabaseID <= 0 && req.Database == "" && req.User == "" {
		http.Error(w, `{"error":"choose a database or fill in the connection fields"}`, http.StatusBadRequest)
		return
	}

	spec, err := s.resolveSchemaSpec(r.Context(), currentUser(r).ID, &req)
	if err != nil {
		if err == errInvalidSchemaSpec {
			http.Error(w, `{"error":"a database name is required"}`, http.StatusBadRequest)
			return
		}
		if err == errNotFound {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		writeErr(w, err)
		return
	}

	dsn := spec.dsn()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		http.Error(w, jsonError(fmt.Errorf("invalid connection string")), http.StatusBadRequest)
		return
	}
	cfg.ConnectTimeout = 5 * time.Second
	conn, err := pgx.ConnectConfig(r.Context(), cfg)
	if err != nil {
		writeRunErr(w, fmt.Errorf("could not connect: %w", err))
		return
	}
	defer conn.Close(r.Context())

	schema, err := dumpSchema(r.Context(), conn)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"schema": schema})
}
