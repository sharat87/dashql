package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// databaseAgentSQLTimeout bounds one approved execute_sql call. Generous
// because a schema change (an index on a big table, a backfill) legitimately
// takes a while.
const databaseAgentSQLTimeout = 60 * time.Second

// executeDatabaseSQL runs sql — one or more statements, any kind — against
// database id in a single transaction and renders every statement's result
// for the model: rows for a result set (capped like the dashboard agent's
// reads), the command tag otherwise. Any failure rolls the whole call back
// and is reported as the error. The simple protocol is used deliberately:
// it is what allows several statements in one call and yields a result per
// statement.
func (s *Server) executeDatabaseSQL(ctx context.Context, userID, databaseID int64, sql string) string {
	if strings.TrimSpace(sql) == "" {
		return "error: sql must not be empty"
	}
	conn, err := s.connectDatabase(ctx, userID, databaseID)
	if err != nil {
		return "error: " + err.Error()
	}
	defer conn.Close(ctx)

	qctx, cancel := context.WithTimeout(ctx, databaseAgentSQLTimeout)
	defer cancel()

	tx, err := conn.Begin(qctx)
	if err != nil {
		return "error: " + err.Error()
	}
	defer tx.Rollback(qctx)

	var results []string
	mrr := conn.PgConn().Exec(qctx, sql)
	for mrr.NextResult() {
		rr := mrr.ResultReader()
		fields := rr.FieldDescriptions()
		names := make([]string, len(fields))
		for i, f := range fields {
			names[i] = f.Name
		}
		var rows []map[string]any
		truncated := false
		for rr.NextRow() {
			if len(rows) >= executeSQLMaxRows {
				truncated = true
				continue // drain; the reader must be read to completion
			}
			vals := rr.Values()
			row := make(map[string]any, len(names))
			for i, name := range names {
				row[name] = textCell(vals[i])
			}
			rows = append(rows, row)
		}
		tag, err := rr.Close()
		if err != nil {
			mrr.Close()
			return "error: " + userQueryError(err)
		}
		if len(fields) == 0 {
			results = append(results, tag.String())
			continue
		}
		var sb strings.Builder
		if truncated {
			fmt.Fprintf(&sb, "First %d rows (more exist):\n", len(rows))
		} else {
			fmt.Fprintf(&sb, "%d row(s):\n", len(rows))
		}
		if rows == nil {
			rows = []map[string]any{}
		}
		if bs, err := json.Marshal(rows); err == nil {
			sb.Write(bs)
		} else {
			sb.WriteString("(could not render rows)")
		}
		results = append(results, sb.String())
	}
	if err := mrr.Close(); err != nil {
		return "error: " + userQueryError(err)
	}
	if err := tx.Commit(qctx); err != nil {
		return "error: " + err.Error()
	}

	if len(results) == 1 {
		return results[0]
	}
	var sb strings.Builder
	for i, r := range results {
		if i > 0 {
			sb.WriteString("\n\n")
		}
		fmt.Fprintf(&sb, "statement %d: %s", i+1, r)
	}
	return sb.String()
}

// textCell renders one simple-protocol cell (text format, nil for NULL) for
// the model, truncated like the dashboard agent's cells.
func textCell(v []byte) any {
	if v == nil {
		return nil
	}
	str := string(v)
	if n := len([]rune(str)); n > executeSQLMaxCell {
		str = string([]rune(str)[:executeSQLMaxCell]) + "…"
	}
	return str
}
