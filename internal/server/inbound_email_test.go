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
// signature is HMAC-SHA256 over "id.timestamp.body" keyed with the
// base64-decoded portion of the whsec_ secret, and verification must accept a
// correct signature and reject every mutation.
func TestVerifySvixSignature(t *testing.T) {
	// A real-looking secret: whsec_ followed by base64-encoded key bytes.
	const secret = "whsec_cGxlYXNlLXVzZS1zdmZ4LXNlY3JldA==" // "please-use-svfx-secret"
	const keyB64 = "cGxlYXNlLXVzZS1zdmZ4LXNlY3JldA=="
	t.Setenv("RESEND_WEBHOOK_SECRET", secret)

	body := []byte(`{"type":"email.received","data":{"email_id":"x"}}`)
	id := "msg_123"
	ts := fmt.Sprintf("%d", time.Now().Unix())

	sign := func(secret, signed string) string {
		key, err := base64.StdEncoding.DecodeString(secret)
		if err != nil {
			t.Fatalf("decoding test secret %q: %v", secret, err)
		}
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(signed))
		return base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	signed := id + "." + ts + "." + string(body)

	t.Run("valid", func(t *testing.T) {
		sig := sign(keyB64, signed)
		if !verifySvixSignature(body, id, ts, sig) {
			t.Fatal("a correctly signed webhook must verify")
		}
	})
	t.Run("versioned signature", func(t *testing.T) {
		sig := "v1," + sign(keyB64, signed)
		if !verifySvixSignature(body, id, ts, sig) {
			t.Fatal("a v1,-prefixed signature must verify")
		}
	})
	t.Run("tampered body", func(t *testing.T) {
		sig := sign(keyB64, signed)
		if verifySvixSignature([]byte(`{"type":"email.received","data":{"email_id":"y"}}`), id, ts, sig) {
			t.Fatal("a tampered body must not verify")
		}
	})
	t.Run("wrong secret", func(t *testing.T) {
		sig := sign("c29tZW90aGVyc2VjcmV0", signed) // "someothersecret"
		if verifySvixSignature(body, id, ts, sig) {
			t.Fatal("a signature under the wrong secret must not verify")
		}
	})
	t.Run("missing headers", func(t *testing.T) {
		if verifySvixSignature(body, "", ts, sign(keyB64, signed)) {
			t.Fatal("a missing id must not verify")
		}
		if verifySvixSignature(body, id, "", sign(keyB64, signed)) {
			t.Fatal("a missing timestamp must not verify")
		}
		if verifySvixSignature(body, id, ts, "") {
			t.Fatal("a missing signature must not verify")
		}
	})
	t.Run("stale timestamp", func(t *testing.T) {
		stale := fmt.Sprintf("%d", time.Now().Add(-11*time.Minute).Unix())
		staleSigned := id + "." + stale + "." + string(body)
		sig := sign(keyB64, staleSigned)
		if verifySvixSignature(body, id, stale, sig) {
			t.Fatal("a timestamp >5 minutes old must not verify")
		}
	})
	t.Run("non-base64 secret", func(t *testing.T) {
		t.Setenv("RESEND_WEBHOOK_SECRET", "whsec_!!!not-base64!!!")
		if verifySvixSignature(body, id, ts, sign(keyB64, signed)) {
			t.Fatal("a non-base64 secret must never verify")
		}
	})
	t.Run("missing secret", func(t *testing.T) {
		t.Setenv("RESEND_WEBHOOK_SECRET", "")
		if verifySvixSignature(body, id, ts, sign(keyB64, signed)) {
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
