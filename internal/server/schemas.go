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

// schemaTable is one table's reconstructed DDL.
type schemaTable struct {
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
	return sb.String()
}

// schemaRows builds the ordered, rendered table DDL.
func renderSchema(tables map[string]*schemaTableBuilder) []schemaTable {
	out := []schemaTable{}
	for _, tb := range tables {
		out = append(out, schemaTable{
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
	return out
}

// handleSchema handles POST /api/databases/schema. It connects to the
// resolved target database and returns formatted CREATE TABLE statements for
// its user tables (system schemas excluded).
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

	tables, err := schemaQueryColumns(r.Context(), conn)
	if err != nil {
		writeRunErr(w, err)
		return
	}
	if err := schemaQueryConstraints(r.Context(), conn, tables); err != nil {
		writeRunErr(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"schema": renderSchema(tables),
	})
}
