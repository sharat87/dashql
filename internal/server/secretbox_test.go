package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// mustSealSecret seals a credential for a fixture row written straight to
// the database, as the handlers would have stored it.
func mustSealSecret(t *testing.T, plain string) string {
	t.Helper()
	sealed, err := sealSecret(plain)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

func TestSecretRoundTrip(t *testing.T) {
	for _, plain := range []string{"", "hunter2", "pässwörd with spaces"} {
		sealed := mustSealSecret(t, plain)
		if !strings.HasPrefix(sealed, sealedPrefix) || (plain != "" && strings.Contains(sealed, plain)) {
			t.Fatalf("sealed %q as %q", plain, sealed)
		}
		if again := mustSealSecret(t, plain); again == sealed {
			t.Fatalf("two seals of %q are identical: the nonce is not fresh", plain)
		}
		got, err := openSecret(sealed)
		if err != nil || got != plain {
			t.Fatalf("open(seal(%q)) = %q, %v", plain, got, err)
		}
	}
}

// A plain value is refused rather than read, and so is one sealed under
// another key or tampered with.
func TestOpenSecretRefuses(t *testing.T) {
	if _, err := openSecret("hunter2"); err == nil {
		t.Fatal("a plaintext value was accepted")
	}
	sealed := mustSealSecret(t, "hunter2")
	tampered := sealed[:len(sealed)-2] + "AA"
	if _, err := openSecret(tampered); err == nil {
		t.Fatal("a tampered value was accepted")
	}
	t.Setenv(secretsKeyEnv, "Hx4dHBsaGRgXFhUUExIREA8ODQwLCgkIBwYFBAMCAQA=")
	if _, err := openSecret(sealed); err == nil {
		t.Fatal("a value sealed under another key was accepted")
	}
}

func TestCheckSecretsKey(t *testing.T) {
	for _, bad := range []string{"", "not base64!", "c2hvcnQ="} {
		t.Setenv(secretsKeyEnv, bad)
		if CheckSecretsKey() == nil {
			t.Fatalf("key %q was accepted", bad)
		}
	}
}

// Rows written before encryption existed are sealed at boot, and are then
// read like any other: a key connection hands out its key.
func TestSealStoredSecrets(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	const key = "sk-plain-0123456789"
	var id int64
	if err := s.db.QueryRow(ctx,
		`INSERT INTO connections (team_id, title, kind, secret) VALUES ($1, 'Legacy', 'key', $2) RETURNING id`,
		teamOf(uid), key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := (connectionProvider{s: s, teamID: teamOf(uid)}).Token(ctx, "Legacy"); err == nil {
		t.Fatal("a plaintext secret was read")
	}

	if err := sealStoredSecrets(ctx, s.db, teamOf(uid)); err != nil {
		t.Fatal(err)
	}
	var secret, access string
	if err := s.db.QueryRow(ctx, `SELECT secret, access_token FROM connections WHERE id = $1`, id).Scan(&secret, &access); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, sealedPrefix) || !strings.HasPrefix(access, sealedPrefix) || strings.Contains(secret, key) {
		t.Fatalf("not sealed: secret %q, access_token %q", secret, access)
	}
	got, err := (connectionProvider{s: s, teamID: teamOf(uid)}).Token(ctx, "Legacy")
	if err != nil || got != key {
		t.Fatalf("Token = %q, %v", got, err)
	}

	// A second pass finds nothing left to seal and changes nothing.
	if err := sealStoredSecrets(ctx, s.db, teamOf(uid)); err != nil {
		t.Fatal(err)
	}
	var again string
	if err := s.db.QueryRow(ctx, `SELECT secret FROM connections WHERE id = $1`, id).Scan(&again); err != nil {
		t.Fatal(err)
	}
	if again != secret {
		t.Fatal("an already sealed secret was sealed again")
	}
}

// A key saved through the API is stored sealed, never as itself.
func TestConnectionKeyStoredSealed(t *testing.T) {
	s, uid := newTestAgentServer(t)
	const key = "sk-live-sealed-0123456789"
	id := connID(t, doConn(t, s, uid, http.MethodPost, "/api/connections", map[string]string{"title": "Sealed", "secret": key}))
	var secret, access string
	if err := s.db.QueryRow(context.Background(), `SELECT secret, access_token FROM connections WHERE id = $1`, id).Scan(&secret, &access); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(secret, key) || !strings.HasPrefix(secret, sealedPrefix) || !strings.HasPrefix(access, sealedPrefix) {
		t.Fatalf("stored secret %q, access_token %q", secret, access)
	}
}
