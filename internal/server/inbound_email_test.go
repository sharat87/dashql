package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"regexp"
	"testing"
	"time"
)

// TestNewEmailToken checks the token shape: 38 base36 chars ([0-9a-z]),
// fixed-width, unique, and free of the characters that make a bad email
// local-part (no case, no `-`/`_`/`+`).
func TestNewEmailToken(t *testing.T) {
	base36 := regexp.MustCompile(`^[0-9a-z]{38}$`)
	a, err := newEmailToken()
	if err != nil {
		t.Fatalf("newEmailToken: %v", err)
	}
	b, err := newEmailToken()
	if err != nil {
		t.Fatalf("newEmailToken: %v", err)
	}
	for _, tok := range []string{a, b} {
		if !base36.MatchString(tok) {
			t.Errorf("newEmailToken() = %q, want 38 chars of [0-9a-z]", tok)
		}
	}
	if a == b {
		t.Error("two tokens must differ")
	}
}

// TestVerifySvixSignature checks the Svix signing scheme end-to-end: the
// signature is HMAC-SHA256 over "id.timestamp.body" under the secret, and
// verification must accept a correct signature and reject every mutation.
func TestVerifySvixSignature(t *testing.T) {
	const secret = "whsec_testsecret"
	t.Setenv("RESEND_WEBHOOK_SECRET", secret)

	body := []byte(`{"type":"email.received","data":{"email_id":"x"}}`)
	id := "msg_123"
	ts := fmt.Sprintf("%d", time.Now().Unix())

	sign := func(secret, signed string) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(signed))
		return base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	signed := id + "." + ts + "." + string(body)

	t.Run("valid", func(t *testing.T) {
		sig := sign("testsecret", signed)
		if !verifySvixSignature(body, id, ts, sig) {
			t.Fatal("a correctly signed webhook must verify")
		}
	})
	t.Run("versioned signature", func(t *testing.T) {
		sig := "v1," + sign("testsecret", signed)
		if !verifySvixSignature(body, id, ts, sig) {
			t.Fatal("a v1,-prefixed signature must verify")
		}
	})
	t.Run("tampered body", func(t *testing.T) {
		sig := sign("testsecret", signed)
		if verifySvixSignature([]byte(`{"type":"email.received","data":{"email_id":"y"}}`), id, ts, sig) {
			t.Fatal("a tampered body must not verify")
		}
	})
	t.Run("wrong secret", func(t *testing.T) {
		sig := sign("someothersecret", signed)
		if verifySvixSignature(body, id, ts, sig) {
			t.Fatal("a signature under the wrong secret must not verify")
		}
	})
	t.Run("missing headers", func(t *testing.T) {
		if verifySvixSignature(body, "", ts, sign("testsecret", signed)) {
			t.Fatal("a missing id must not verify")
		}
		if verifySvixSignature(body, id, "", sign("testsecret", signed)) {
			t.Fatal("a missing timestamp must not verify")
		}
		if verifySvixSignature(body, id, ts, "") {
			t.Fatal("a missing signature must not verify")
		}
	})
	t.Run("stale timestamp", func(t *testing.T) {
		stale := fmt.Sprintf("%d", time.Now().Add(-11*time.Minute).Unix())
		staleSigned := id + "." + stale + "." + string(body)
		sig := sign("testsecret", staleSigned)
		if verifySvixSignature(body, id, stale, sig) {
			t.Fatal("a timestamp >5 minutes old must not verify")
		}
	})
	t.Run("missing secret", func(t *testing.T) {
		t.Setenv("RESEND_WEBHOOK_SECRET", "")
		if verifySvixSignature(body, id, ts, sign("testsecret", signed)) {
			t.Fatal("an unset secret must never verify")
		}
	})
}

// TestEmailLocalPart covers extracting the routing key from a recipient
// address; the token is everything before the first '@'.
func TestEmailLocalPart(t *testing.T) {
	cases := []struct {
		addr string
		want string
		ok   bool
	}{
		{"abc@in.sharats.me", "abc", true},
		{"a-b_c@example.com", "a-b_c", true},
		{"noat", "", false},
		{"@empty", "", false},
		{"  pad@x.com  ", "pad", true},
	}
	for _, c := range cases {
		got, ok := emailLocalPart(c.addr)
		if got != c.want || ok != c.ok {
			t.Errorf("emailLocalPart(%q) = %q,%v; want %q,%v", c.addr, got, ok, c.want, c.ok)
		}
	}
}
