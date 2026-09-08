package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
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

// TestInboundEmailHandlerRecordsReceipt drives the webhook end to end
// against the test database: a signed email.received payload starts a run
// and leaves a receipt naming the script, the run, and the envelope; a
// retried delivery (same email_id) is a 204 duplicate and leaves the receipt
// untouched.
func TestInboundEmailHandlerRecordsReceipt(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()

	token, err := newEmailToken()
	if err != nil {
		t.Fatalf("newEmailToken: %v", err)
	}
	var scriptID int64
	if err := s.db.QueryRow(ctx,
		`INSERT INTO scripts (title, code, enabled, email_token, user_id) VALUES ($1, $2, true, $3, $4) RETURNING id`,
		"Mail trigger", "function main(e){ console.log(e.subject, e.text) }", token, uid).Scan(&scriptID); err != nil {
		t.Fatalf("create script: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM scripts WHERE id = $1`, scriptID) })

	emailID := fmt.Sprintf("em_test_%d", time.Now().UnixNano())
	recipient := composeEmailAddress(token)

	var mu sync.Mutex
	var lastPath, lastAuth string
	var fetches int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		lastPath, lastAuth = req.URL.Path, req.Header.Get("Authorization")
		fetches++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(receivedEmailMessage{
			ID: emailID, From: "buyer@example.com", To: []string{recipient}, Subject: "Order 42",
			Text: "hello body", HTML: "<p>hello</p>",
		})
	}))
	t.Cleanup(srv.Close)
	oldURL := resendReceivingURL
	resendReceivingURL = srv.URL + "/"
	t.Cleanup(func() { resendReceivingURL = oldURL })
	t.Setenv("RESEND_API_KEY", "testkey")

	const webhookSecret = "whsec_cGxlYXNlLXVzZS1zdmZ4LXNlY3JldA==" // "please-use-svfx-secret"
	const webhookKeyB64 = "cGxlYXNlLXVzZS1zdmZ4LXNlY3JldA=="
	t.Setenv("RESEND_WEBHOOK_SECRET", webhookSecret)

	body := []byte(fmt.Sprintf(
		`{"type":"email.received","data":{"email_id":%q,"from":"buyer@example.com","to":[%q],"subject":"Order 42","attachments":[]}}`,
		emailID, recipient))
	svixID := "msg_" + emailID
	sign := func(ts string) string {
		key, err := base64.StdEncoding.DecodeString(webhookKeyB64)
		if err != nil {
			t.Fatalf("decode test key: %v", err)
		}
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(svixID + "." + ts + "." + string(body)))
		return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	post := func() *httptest.ResponseRecorder {
		ts := fmt.Sprintf("%d", time.Now().Unix())
		req := httptest.NewRequest(http.MethodPost, inboundEmailPath, bytes.NewReader(body))
		req.Header.Set("svix-id", svixID)
		req.Header.Set("svix-timestamp", ts)
		req.Header.Set("svix-signature", sign(ts))
		rec := httptest.NewRecorder()
		s.inboundEmailHandler(rec, req)
		return rec
	}

	rec := post()
	if rec.Code != http.StatusOK {
		t.Fatalf("first delivery: %d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["handled"] != true {
		t.Fatalf("first delivery body: %s (%v)", rec.Body.String(), err)
	}
	runIDf, ok := resp["runId"].(float64)
	if !ok {
		t.Fatalf("no runId in response: %s", rec.Body.String())
	}
	runID := int64(runIDf)

	mu.Lock()
	if lastPath != "/"+emailID || lastAuth != "Bearer testkey" {
		t.Errorf("fetch: path=%q auth=%q", lastPath, lastAuth)
	}
	mu.Unlock()

	// Let the run finish (it starts in a goroutine) before reading it back.
	deadline := time.Now().Add(2 * time.Second)
	for {
		var status string
		if err := s.db.QueryRow(ctx, `SELECT status FROM script_runs WHERE id = $1`, runID).Scan(&status); err != nil {
			t.Fatalf("poll run status: %v", err)
		}
		if status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not finish in time")
		}
		time.Sleep(10 * time.Millisecond)
	}

	var gotScriptID int64
	var gotRunID *int64
	var gotSender, gotSubject string
	var gotRecipients []string
	if err := s.db.QueryRow(ctx,
		`SELECT script_id, run_id, sender, recipients, subject FROM inbound_emails WHERE email_id = $1`, emailID).
		Scan(&gotScriptID, &gotRunID, &gotSender, &gotRecipients, &gotSubject); err != nil {
		t.Fatalf("receipt row: %v", err)
	}
	if gotScriptID != scriptID {
		t.Errorf("receipt script_id = %d, want %d", gotScriptID, scriptID)
	}
	if gotRunID == nil || *gotRunID != runID {
		t.Errorf("receipt run_id = %v, want %d", gotRunID, runID)
	}
	if gotSender != "buyer@example.com" {
		t.Errorf("receipt sender = %q", gotSender)
	}
	if gotSubject != "Order 42" {
		t.Errorf("receipt subject = %q", gotSubject)
	}
	if len(gotRecipients) != 1 || gotRecipients[0] != recipient {
		t.Errorf("receipt recipients = %v, want [%q]", gotRecipients, recipient)
	}

	// A retried delivery (same email_id) must not re-run the script.
	rec = post()
	if rec.Code != http.StatusNoContent {
		t.Fatalf("duplicate delivery: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("duplicate delivery must have no body (204), got %q", rec.Body.String())
	}
	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM inbound_emails WHERE email_id = $1`, emailID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("receipt rows after duplicate: %d (%v)", n, err)
	}
}
