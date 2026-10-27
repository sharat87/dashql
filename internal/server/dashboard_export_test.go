package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestExportDashboard drives POST /api/dashboards/{id}/export through the
// router: a table exports as a CSV attachment named after the dashboard and
// widget, with its params bound, its sort applied, NULL as an empty cell and
// awkward text quoted; a table past maxExportRows, a markdown widget and
// another user's dashboard are JSON errors (400, 400, 404). DB-backed.
func TestExportDashboard(t *testing.T) {
	s, uid := newTestAgentServer(t)
	insertTestDatabase(t, s, uid)

	code := "function main() {\n" +
		"  return [\n" +
		"    markdown(\"# Export\"),\n" +
		"    sqlToTable(db`" + testDBTitle + "`, \"SELECT g AS n, 'a,\\\"b' AS s, NULL::text AS z, $k::int AS k FROM generate_series(1, 3) g\"),\n" +
		"    sqlToTable(db`" + testDBTitle + "`, \"SELECT g FROM generate_series(1, " + strconv.Itoa(maxExportRows+1) + ") g\")\n" +
		"  ]\n" +
		"}"
	codeJSON, _ := json.Marshal(code)
	body := fmt.Sprintf(`{"title":"Export: Q3 report","description":"","code":%s}`, codeJSON)
	rec := httptest.NewRecorder()
	s.createDashboard(rec, withTestUser(httptest.NewRequest(http.MethodPost, "/api/dashboards", strings.NewReader(body)), uid))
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
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM dashboards WHERE id = $1`, id) })
	path := "/api/dashboards/" + strconv.FormatInt(id, 10) + "/export"

	d, err := s.fetchEvaluatedDashboard(context.Background(), teamOf(uid), id)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	// Bodies below name a table as W0..W2; export swaps in that widget's id.
	export := func(userID int64, body string) *httptest.ResponseRecorder {
		for i, w := range d.Widgets {
			body = strings.ReplaceAll(body, "W"+strconv.Itoa(i), w.ID)
		}
		rec := httptest.NewRecorder()
		s.routeDashboardDetail(rec, withTestUser(httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)), userID))
		return rec
	}
	jsonError := func(rec *httptest.ResponseRecorder, status int, want string) {
		t.Helper()
		if rec.Code != status {
			t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("error Content-Type = %q, want application/json", ct)
		}
		var e struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || !strings.Contains(e.Error, want) {
			t.Fatalf("error body %q, want one mentioning %q", rec.Body.String(), want)
		}
	}

	// The table, sorted by n descending, $k bound.
	rec = export(uid, `{"widget":"W1","params":{"k":7},"sort":{"col":1,"dir":"desc"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("export: %d %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="export-q3-report-1.csv"` {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	records, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV %q: %v", rec.Body.String(), err)
	}
	want := [][]string{
		{"n", "s", "z", "k"},
		{"3", `a,"b`, "", "7"},
		{"2", `a,"b`, "", "7"},
		{"1", `a,"b`, "", "7"},
	}
	if fmt.Sprint(records) != fmt.Sprint(want) {
		t.Fatalf("CSV = %q, want %q", records, want)
	}

	// Past the cap: refused before any CSV, not cut short.
	jsonError(export(uid, `{"widget":"W2"}`), http.StatusBadRequest, "more than "+strconv.Itoa(maxExportRows)+" rows")

	// Not a table, and a bad sort.
	jsonError(export(uid, `{"widget":"W0"}`), http.StatusBadRequest, "not a table")
	// An id from another version of the code names nothing: 412, reload.
	jsonError(export(uid, `{"widget":"000000000000"}`), http.StatusPreconditionFailed, "has changed")
	jsonError(export(uid, `{"widget":"W1","sort":{"col":1,"dir":"up"}}`), http.StatusBadRequest, "sort.dir")

	// Another user's dashboard is indistinguishable from a missing one.
	_, other := newTestAgentServer(t)
	jsonError(export(other, `{"widget":"W1"}`), http.StatusNotFound, "not found")
}

// TestCSVCell pins how values that aren't plain text are written: dates as
// dates, a naive timestamp as its wall-clock value, a timestamptz in UTC, a
// uuid in its usual form, numbers and JSON as their JSON text.
func TestCSVCell(t *testing.T) {
	ts := time.Date(2026, 10, 8, 14, 30, 5, 0, time.FixedZone("IST", 19800))
	cases := []struct {
		v    any
		oid  uint32
		want string
	}{
		{nil, 0, ""},
		{"x", 0, "x"},
		{true, pgBoolOID, "true"},
		{int64(42), pgInt8OID, "42"},
		{1.5, pgFloat8OID, "1.5"},
		{ts, pgDateOID, "2026-10-08"},
		{ts, pgTimestamp, "2026-10-08 14:30:05"},
		{ts, pgTimestamptz, "2026-10-08T09:00:05Z"},
		{[16]byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0, 1, 2, 3, 4, 5, 6, 7}, 2950, "12345678-9abc-def0-0001-020304050607"},
		{map[string]any{"a": 1}, 3802, `{"a":1}`},
	}
	for _, c := range cases {
		if got := csvCell(c.v, c.oid); got != c.want {
			t.Errorf("csvCell(%v, %d) = %q, want %q", c.v, c.oid, got, c.want)
		}
	}
}

// TestExportFilename pins the attachment name: a slug of the title plus the
// widget index, with a fallback for a title with no letters or digits.
func TestExportFilename(t *testing.T) {
	cases := map[string]string{
		"Export: Q3 report": "export-q3-report-2.csv",
		"  --Sales--  ":     "sales-2.csv",
		"???":               "dashboard-2.csv",
	}
	for title, want := range cases {
		if got := exportFilename(title, 2); got != want {
			t.Errorf("exportFilename(%q) = %q, want %q", title, got, want)
		}
	}
}
