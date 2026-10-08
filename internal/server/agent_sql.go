package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// executeSQLTimeout bounds one approved execute_sql call, and one run of the
// database page's SQL console. Generous because a schema change (an index on
// a big table, a backfill) legitimately takes a while.
const executeSQLTimeout = 60 * time.Second

// sqlStatementResult is one statement's outcome from runDatabaseSQL: a result
// set (Columns non-empty, Rows capped, Truncated when more existed) or just
// the command tag (`INSERT 0 2`, `CREATE TABLE`) and the rows it affected.
type sqlStatementResult struct {
	Columns      []string
	Rows         [][]any
	Truncated    bool
	Command      string
	RowsAffected int64
}

// sqlInputError is a failure that is the caller's to fix and safe to show
// as-is: empty SQL, a timeout.
type sqlInputError struct{ msg string }

func (e *sqlInputError) Error() string { return e.msg }

// runDatabaseSQL runs sql — one or more statements, any kind — against
// database id in a single transaction and returns every statement's result,
// each result set capped at maxRows rows and each cell at maxCell runes. Any
// failure rolls the whole call back. The simple protocol is used
// deliberately: it is what allows several statements in one call and yields
// a result per statement; every cell comes back as Postgres's text form (nil
// for NULL). It is the one executor behind the agent's execute_sql and the
// database page's console (POST /api/databases/{id}/query).
func (s *Server) runDatabaseSQL(ctx context.Context, userID, databaseID int64, sql string, maxRows, maxCell int) ([]sqlStatementResult, error) {
	if strings.TrimSpace(sql) == "" {
		return nil, &sqlInputError{"sql must not be empty"}
	}
	conn, err := s.connectDatabase(ctx, userID, databaseID)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)

	qctx, cancel := context.WithTimeout(ctx, executeSQLTimeout)
	defer cancel()
	timedOut := func(err error) error {
		if errors.Is(qctx.Err(), context.DeadlineExceeded) {
			return &sqlInputError{fmt.Sprintf("timed out after %s", executeSQLTimeout)}
		}
		return err
	}

	tx, err := conn.Begin(qctx)
	if err != nil {
		return nil, timedOut(err)
	}
	defer tx.Rollback(qctx)

	var results []sqlStatementResult
	mrr := conn.PgConn().Exec(qctx, sql)
	for mrr.NextResult() {
		rr := mrr.ResultReader()
		fields := rr.FieldDescriptions()
		res := sqlStatementResult{Columns: make([]string, len(fields)), Rows: [][]any{}}
		for i, f := range fields {
			res.Columns[i] = f.Name
		}
		for rr.NextRow() {
			if len(res.Rows) >= maxRows {
				res.Truncated = true
				continue // drain; the reader must be read to completion
			}
			vals := rr.Values()
			row := make([]any, len(vals))
			for i, v := range vals {
				row[i] = textCell(v, maxCell)
			}
			res.Rows = append(res.Rows, row)
		}
		tag, err := rr.Close()
		if err != nil {
			mrr.Close()
			return nil, timedOut(err)
		}
		res.Command = tag.String()
		res.RowsAffected = tag.RowsAffected()
		results = append(results, res)
	}
	if err := mrr.Close(); err != nil {
		return nil, timedOut(err)
	}
	if err := tx.Commit(qctx); err != nil {
		return nil, timedOut(err)
	}
	return results, nil
}

// executeDatabaseSQL is execute_sql: runDatabaseSQL capped for a transcript
// (the agent needs shape signal, not the whole table), each statement
// rendered for the model — rows as JSON objects for a result set, the
// command tag otherwise — and any failure as "error: …".
func (s *Server) executeDatabaseSQL(ctx context.Context, userID, databaseID int64, sql string) string {
	stmts, err := s.runDatabaseSQL(ctx, userID, databaseID, sql, executeSQLMaxRows, executeSQLMaxCell)
	if err != nil {
		return "error: " + userQueryError(err)
	}
	results := make([]string, 0, len(stmts))
	for _, st := range stmts {
		if len(st.Columns) == 0 {
			results = append(results, st.Command)
			continue
		}
		rows := make([]map[string]any, len(st.Rows))
		for i, r := range st.Rows {
			row := make(map[string]any, len(st.Columns))
			for j, name := range st.Columns {
				row[name] = r[j]
			}
			rows[i] = row
		}
		var sb strings.Builder
		if st.Truncated {
			fmt.Fprintf(&sb, "First %d rows (more exist):\n", len(rows))
		} else {
			fmt.Fprintf(&sb, "%d row(s):\n", len(rows))
		}
		if bs, err := json.Marshal(rows); err == nil {
			sb.Write(bs)
		} else {
			sb.WriteString("(could not render rows)")
		}
		results = append(results, sb.String())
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

// textCell renders one simple-protocol cell (text format, nil for NULL),
// truncated to max runes.
func textCell(v []byte, max int) any {
	if v == nil {
		return nil
	}
	str := string(v)
	if n := len([]rune(str)); n > max {
		str = string([]rune(str)[:max]) + "…"
	}
	return str
}
