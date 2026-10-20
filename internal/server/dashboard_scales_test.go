package server

import (
	"context"
	"os"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestRunPagedQueryScales pins what the page pads numeric columns to: the
// most decimal places a value carries in Postgres, which the JSON number
// loses (round(4865, 2) is 4865.00, sent as 4865). Other columns get null.
func TestRunPagedQueryScales(t *testing.T) {
	url := os.Getenv("DB_URL")
	if url == "" {
		t.Skip("DB_URL not set; skipping DB-backed test")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	resp, err := runPagedQuery(ctx, conn, `
		SELECT 1023 AS order_id, round(4865::numeric, 2) AS revenue, 2.5::float8 AS ratio, 3::numeric AS whole
		UNION ALL SELECT 7, 15.5, 1.25, 4`, nil, nil, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := resp["scales"], []any{nil, 2, nil, 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scales = %v, want %v", got, want)
	}
}
