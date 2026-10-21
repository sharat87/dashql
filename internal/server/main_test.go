package server

import (
	"os"
	"testing"
)

// TestMain clears RESEND_API_KEY so no test can send real mail, even when
// run with the full .env sourced (make test): a send in a test then fails
// with "RESEND_API_KEY is not set" instead of reaching Resend. It also gives
// a bare `go test` a SECRETS_KEY, so stored credentials can be sealed; with
// .env sourced the real key is used, since tests share the dev database.
func TestMain(m *testing.M) {
	os.Unsetenv("RESEND_API_KEY")
	if os.Getenv(secretsKeyEnv) == "" {
		os.Setenv(secretsKeyEnv, "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=")
	}
	os.Exit(m.Run())
}
