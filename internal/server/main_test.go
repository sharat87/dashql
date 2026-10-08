package server

import (
	"os"
	"testing"
)

// TestMain clears RESEND_API_KEY so no test can send real mail, even when
// run with the full .env sourced (make test): a send in a test then fails
// with "RESEND_API_KEY is not set" instead of reaching Resend.
func TestMain(m *testing.M) {
	os.Unsetenv("RESEND_API_KEY")
	os.Exit(m.Run())
}
