package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestWriteRunErrSurfacesPgError(t *testing.T) {
	// A Postgres error from running the user's query must reach the client as
	// a 400 with the real message — not the masked generic "internal error".
	pgErrs := []*pgconn.PgError{
		{Code: "42P01", Message: `relation "users" does not exist`},
		{Code: "42703", Message: `column "foo" of relation "bar" does not exist`},
		{Code: "42601", Message: "syntax error at or near \"SELEC\""},
	}
	for _, pgErr := range pgErrs {
		rec := httptest.NewRecorder()
		writeRunErr(rec, pgErr)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("code = %d, want 400 for %q", rec.Code, pgErr.Message)
		}
		// Decode the JSON so escaped quotes match the real message.
		var body struct {
			Error string `json:"error"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("decode body %q: %v", rec.Body.String(), err)
		}
		if body.Error != pgErr.Message {
			t.Errorf("error = %q, want %q", body.Error, pgErr.Message)
		}
		if strings.Contains(body.Error, "internal error") {
			t.Errorf("error %q must not be the masked internal error", body.Error)
		}
	}
}

func TestWriteRunErrFallsThrough(t *testing.T) {
	// A non-Postgres error is not the query's fault; it stays conservative.
	rec := httptest.NewRecorder()
	writeRunErr(rec, errors.New("boom"))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("code = %d, want 500 for non-pg error", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "internal error") {
		t.Errorf("body %q should be the generic internal error", rec.Body.String())
	}
}
