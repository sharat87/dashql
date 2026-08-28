package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDashboardPreviewRunsCurrentSQL verifies the edit page's live preview
// endpoint (POST /api/databases/preview) runs the supplied unsaved SQL against
// the given database and returns the same RunResult shape as a saved run,
// honoring the declared params (bind + filter). DB-backed.
func TestDashboardPreviewRunsCurrentSQL(t *testing.T) {
	s, uid := newTestAgentServer(t)
	dbID := insertTestDatabase(t, s, uid)
	ctx := context.Background()

	drop := "DROP TABLE IF EXISTS preview_test_tmp"
	if _, err := s.db.Exec(ctx, `CREATE TABLE preview_test_tmp (level text, n int)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(ctx, drop) })
	if _, err := s.db.Exec(ctx,
		`INSERT INTO preview_test_tmp VALUES ('ERROR',1),('WARN',2),('ERROR',3)`); err != nil {
		t.Fatalf("insert: %v", err)
	}

	body, _ := json.Marshal(map[string]any{
		"databaseId": dbID,
		"code":       "function main() { return sqlToTable(\"SELECT level, n FROM preview_test_tmp WHERE level = $level ORDER BY n\") }",
		"params":     []map[string]string{{"name": "level", "type": "text"}},
		"values":     map[string]string{"level": "ERROR"},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/databases/preview", strings.NewReader(string(body)))
	req = withTestUser(req, uid)
	s.handleDashboardPreview(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	var out struct {
		Columns []string `json:"columns"`
		Types   []string `json:"types"`
		Rows    [][]any  `json:"rows"`
		Offset  int      `json:"offset"`
		Limit   int      `json:"limit"`
		HasMore bool     `json:"hasMore"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(out.Columns) != 2 || out.Columns[0] != "level" || out.Columns[1] != "n" {
		t.Fatalf("columns = %v, want [level n]", out.Columns)
	}
	// Only the ERROR rows pass the bind filter, ordered by n.
	if len(out.Rows) != 2 {
		t.Fatalf("rows = %v, want 2 ERROR rows", out.Rows)
	}
	got := []string{out.Rows[0][0].(string), out.Rows[1][0].(string)}
	if got[0] != "ERROR" || got[1] != "ERROR" {
		t.Fatalf("level column = %v, want [ERROR ERROR]", got)
	}
}
