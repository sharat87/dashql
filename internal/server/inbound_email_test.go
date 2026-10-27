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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
		{"AbC9@In.Sharats.Me", "abc9", true},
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
		`INSERT INTO scripts (title, code, enabled, email_token, team_id) VALUES ($1, $2, true, $3, $4) RETURNING id`,
		"Mail trigger", "function main(e){ console.log(e.subject, e.text) }", token, teamOf(uid)).Scan(&scriptID); err != nil {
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
			From: "buyer@example.com", To: []string{recipient}, Subject: "Order 42",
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

// inboundEmailTestWebhookSecret is the Svix test secret shared by every
// signed-webhook test in this file (see TestVerifySvixSignature for the
// scheme it exercises: whsec_ prefix wrapping base64 key bytes).
const inboundEmailTestWebhookSecret = "whsec_cGxlYXNlLXVzZS1zdmZ4LXNlY3JldA==" // "please-use-svfx-secret"

// postSignedInboundEmail builds a minimal email.received payload and posts it
// to the webhook handler with a valid Svix signature under
// inboundEmailTestWebhookSecret (the caller must t.Setenv("RESEND_WEBHOOK_SECRET",
// inboundEmailTestWebhookSecret) first). Factored out of
// TestInboundEmailHandlerRecordsReceipt so the skip/unowned tests don't
// repeat the signing dance.
func postSignedInboundEmail(t *testing.T, s *Server, emailID, recipient, subject string) *httptest.ResponseRecorder {
	t.Helper()
	const webhookKeyB64 = "cGxlYXNlLXVzZS1zdmZ4LXNlY3JldA=="
	body := []byte(fmt.Sprintf(
		`{"type":"email.received","data":{"email_id":%q,"from":"buyer@example.com","to":[%q],"subject":%q,"attachments":[]}}`,
		emailID, recipient, subject))
	svixID := "msg_" + emailID
	ts := fmt.Sprintf("%d", time.Now().Unix())
	key, err := base64.StdEncoding.DecodeString(webhookKeyB64)
	if err != nil {
		t.Fatalf("decode test key: %v", err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(svixID + "." + ts + "." + string(body)))
	sig := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest(http.MethodPost, inboundEmailPath, bytes.NewReader(body))
	req.Header.Set("svix-id", svixID)
	req.Header.Set("svix-timestamp", ts)
	req.Header.Set("svix-signature", sig)
	rec := httptest.NewRecorder()
	s.inboundEmailHandler(rec, req)
	return rec
}

// TestInboundEmailHandlerSkipsDisabled covers a delivery whose address
// resolves to a real script that is currently disabled: the webhook still
// answers 204 with an empty body (Resend must see success), but now writes a
// receipt naming the script with no run and skipped = "script disabled" —
// and never fetches the body from Resend, since nothing is going to run.
func TestInboundEmailHandlerSkipsDisabled(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()

	token, err := newEmailToken()
	if err != nil {
		t.Fatalf("newEmailToken: %v", err)
	}
	var scriptID int64
	if err := s.db.QueryRow(ctx,
		`INSERT INTO scripts (title, code, enabled, email_token, team_id) VALUES ($1, $2, false, $3, $4) RETURNING id`,
		"Disabled mailer", "function main(e){ console.log('should not run') }", token, teamOf(uid)).Scan(&scriptID); err != nil {
		t.Fatalf("create script: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM scripts WHERE id = $1`, scriptID) })

	var fetches int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		atomic.AddInt32(&fetches, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(receivedEmailMessage{})
	}))
	t.Cleanup(srv.Close)
	oldURL := resendReceivingURL
	resendReceivingURL = srv.URL + "/"
	t.Cleanup(func() { resendReceivingURL = oldURL })
	t.Setenv("RESEND_API_KEY", "testkey")
	t.Setenv("RESEND_WEBHOOK_SECRET", inboundEmailTestWebhookSecret)

	emailID := fmt.Sprintf("em_test_disabled_%d", time.Now().UnixNano())
	recipient := composeEmailAddress(token)
	rec := postSignedInboundEmail(t, s, emailID, recipient, "Should not run")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("disabled-script delivery: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("204 must have an empty body, got %q", rec.Body.String())
	}
	if n := atomic.LoadInt32(&fetches); n != 0 {
		t.Fatalf("Resend must not be fetched for a disabled script: %d requests", n)
	}

	var gotScriptID *int64
	var gotRunID *int64
	var gotSkipped string
	if err := s.db.QueryRow(ctx, `SELECT script_id, run_id, skipped FROM inbound_emails WHERE email_id = $1`, emailID).
		Scan(&gotScriptID, &gotRunID, &gotSkipped); err != nil {
		t.Fatalf("receipt row: %v", err)
	}
	if gotScriptID == nil || *gotScriptID != scriptID {
		t.Errorf("receipt script_id = %v, want %d", gotScriptID, scriptID)
	}
	if gotRunID != nil {
		t.Errorf("receipt run_id = %v, want nil", gotRunID)
	}
	if gotSkipped != skippedDisabled {
		t.Errorf("receipt skipped = %q, want %q", gotSkipped, skippedDisabled)
	}

	var runCount int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM script_runs WHERE script_id = $1`, scriptID).Scan(&runCount); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if runCount != 0 {
		t.Fatalf("a disabled script must not run: %d script_runs rows", runCount)
	}
}

// TestInboundEmailHandlerRecordsUnownedMail covers a delivery whose address
// matches no script at all: 204, empty body, no Resend fetch, and a receipt
// with script_id NULL and skipped = "no script has this address". It then
// drives the pruning that keeps only the newest unownedReceiptsKept such
// receipts: with the table filled past that bound, one more unowned delivery
// must trim it back to exactly unownedReceiptsKept rows, the newest of which
// is the delivery just posted.
func TestInboundEmailHandlerRecordsUnownedMail(t *testing.T) {
	s, _ := newTestAgentServer(t)
	ctx := context.Background()

	var fetches int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		atomic.AddInt32(&fetches, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(receivedEmailMessage{})
	}))
	t.Cleanup(srv.Close)
	oldURL := resendReceivingURL
	resendReceivingURL = srv.URL + "/"
	t.Cleanup(func() { resendReceivingURL = oldURL })
	t.Setenv("RESEND_API_KEY", "testkey")
	t.Setenv("RESEND_WEBHOOK_SECRET", inboundEmailTestWebhookSecret)

	prefix := fmt.Sprintf("em_test_unowned_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM inbound_emails WHERE email_id LIKE $1`, prefix+"%")
	})

	unknownToken := "zzzznosuchscripttokenzzzz0000000000000"
	recipient := composeEmailAddress(unknownToken)
	emailID := prefix + "_1"
	rec := postSignedInboundEmail(t, s, emailID, recipient, "Nobody home")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("unowned delivery: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("204 must have an empty body, got %q", rec.Body.String())
	}
	if n := atomic.LoadInt32(&fetches); n != 0 {
		t.Fatalf("Resend must not be fetched for unowned mail: %d requests", n)
	}

	var gotScriptID *int64
	var gotSkipped string
	if err := s.db.QueryRow(ctx, `SELECT script_id, skipped FROM inbound_emails WHERE email_id = $1`, emailID).
		Scan(&gotScriptID, &gotSkipped); err != nil {
		t.Fatalf("receipt row: %v", err)
	}
	if gotScriptID != nil {
		t.Errorf("receipt script_id = %v, want nil", gotScriptID)
	}
	if gotSkipped != skippedNoScript {
		t.Errorf("receipt skipped = %q, want %q", gotSkipped, skippedNoScript)
	}

	// Pruning: fill the table with more than unownedReceiptsKept unowned
	// receipts, then one more delivery must trim it back to exactly the
	// newest unownedReceiptsKept rows.
	for i := 0; i < unownedReceiptsKept+5; i++ {
		if _, err := s.db.Exec(ctx,
			`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject, skipped) VALUES ($1, NULL, 'x@y.com', '{}', 'filler', $2)`,
			fmt.Sprintf("%s_fill_%d", prefix, i), skippedNoScript); err != nil {
			t.Fatalf("insert filler receipt %d: %v", i, err)
		}
	}
	lastEmailID := prefix + "_last"
	rec = postSignedInboundEmail(t, s, lastEmailID, recipient, "The newest one")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("final unowned delivery: %d %s", rec.Code, rec.Body.String())
	}

	var n int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM inbound_emails WHERE script_id IS NULL`).Scan(&n); err != nil {
		t.Fatalf("count unowned receipts: %v", err)
	}
	if n != unownedReceiptsKept {
		t.Fatalf("unowned receipts after pruning = %d, want %d", n, unownedReceiptsKept)
	}
	var newestEmailID string
	if err := s.db.QueryRow(ctx, `SELECT email_id FROM inbound_emails WHERE script_id IS NULL ORDER BY id DESC LIMIT 1`).Scan(&newestEmailID); err != nil {
		t.Fatalf("newest unowned receipt: %v", err)
	}
	if newestEmailID != lastEmailID {
		t.Fatalf("newest unowned receipt = %q, want %q", newestEmailID, lastEmailID)
	}
}

// TestInboundEmailFetchFailureReceipt covers a delivery whose body fetch
// fails: the handler still 500s (so Resend retries) but leaves a placeholder
// receipt (skipped LIKE "body fetch failed%", no run). A retry with the
// same email_id, once the fetch succeeds, replaces the placeholder in place
// (claimInboundEmail's ON CONFLICT) and starts a real run; a third identical
// delivery is then a genuine duplicate (204, untouched).
func TestInboundEmailFetchFailureReceipt(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()

	token, err := newEmailToken()
	if err != nil {
		t.Fatalf("newEmailToken: %v", err)
	}
	var scriptID int64
	if err := s.db.QueryRow(ctx,
		`INSERT INTO scripts (title, code, enabled, email_token, team_id) VALUES ($1, $2, true, $3, $4) RETURNING id`,
		"Flaky fetch", "function main(e){ console.log('ran', e.subject) }", token, teamOf(uid)).Scan(&scriptID); err != nil {
		t.Fatalf("create script: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM scripts WHERE id = $1`, scriptID) })

	emailID := fmt.Sprintf("em_test_fetchfail_%d", time.Now().UnixNano())
	recipient := composeEmailAddress(token)

	var mode int32 // 0 = the fetch fails; 1 = it succeeds
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if atomic.LoadInt32(&mode) == 0 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("resend is down"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(receivedEmailMessage{
			From: "buyer@example.com", To: []string{recipient}, Subject: "Order 1", Text: "hi",
		})
	}))
	t.Cleanup(srv.Close)
	oldURL := resendReceivingURL
	resendReceivingURL = srv.URL + "/"
	t.Cleanup(func() { resendReceivingURL = oldURL })
	t.Setenv("RESEND_API_KEY", "testkey")
	t.Setenv("RESEND_WEBHOOK_SECRET", inboundEmailTestWebhookSecret)

	// First delivery: the fetch fails.
	rec := postSignedInboundEmail(t, s, emailID, recipient, "Order 1")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("fetch failure: %d %s", rec.Code, rec.Body.String())
	}

	var gotScriptID *int64
	var gotRunID *int64
	var gotSkipped string
	if err := s.db.QueryRow(ctx, `SELECT script_id, run_id, skipped FROM inbound_emails WHERE email_id = $1`, emailID).
		Scan(&gotScriptID, &gotRunID, &gotSkipped); err != nil {
		t.Fatalf("receipt row: %v", err)
	}
	if gotScriptID == nil || *gotScriptID != scriptID {
		t.Fatalf("receipt script_id = %v, want %d", gotScriptID, scriptID)
	}
	if gotRunID != nil {
		t.Fatalf("receipt run_id = %v, want nil", gotRunID)
	}
	if !strings.HasPrefix(gotSkipped, skippedFetchFailed) {
		t.Fatalf("receipt skipped = %q, want prefix %q", gotSkipped, skippedFetchFailed)
	}

	// Retry (same email_id): the fetch now succeeds, so the run actually
	// starts and the placeholder is replaced.
	atomic.StoreInt32(&mode, 1)
	rec = postSignedInboundEmail(t, s, emailID, recipient, "Order 1")
	if rec.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["handled"] != true {
		t.Fatalf("retry body: %s (%v)", rec.Body.String(), err)
	}
	runIDf, ok := resp["runId"].(float64)
	if !ok {
		t.Fatalf("no runId in retry response: %s", rec.Body.String())
	}
	runID := int64(runIDf)

	deadline := time.Now().Add(2 * time.Second)
	for {
		var status string
		if err := s.db.QueryRow(ctx, `SELECT status FROM script_runs WHERE id = $1`, runID).Scan(&status); err != nil {
			t.Fatalf("poll run: %v", err)
		}
		if status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not finish in time")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := s.db.QueryRow(ctx, `SELECT script_id, run_id, skipped FROM inbound_emails WHERE email_id = $1`, emailID).
		Scan(&gotScriptID, &gotRunID, &gotSkipped); err != nil {
		t.Fatalf("receipt row after retry: %v", err)
	}
	if gotSkipped != "" {
		t.Fatalf("receipt skipped after retry = %q, want empty", gotSkipped)
	}
	if gotRunID == nil || *gotRunID != runID {
		t.Fatalf("receipt run_id after retry = %v, want %d", gotRunID, runID)
	}
	var rowCount int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM inbound_emails WHERE email_id = $1`, emailID).Scan(&rowCount); err != nil || rowCount != 1 {
		t.Fatalf("receipt rows after retry: %d (%v)", rowCount, err)
	}

	// A third identical delivery is now a genuine duplicate.
	rec = postSignedInboundEmail(t, s, emailID, recipient, "Order 1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("duplicate: %d %s", rec.Code, rec.Body.String())
	}
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM inbound_emails WHERE email_id = $1`, emailID).Scan(&rowCount); err != nil || rowCount != 1 {
		t.Fatalf("receipt rows after duplicate: %d (%v)", rowCount, err)
	}
}

// TestInboundEmailAttachmentsReachScript covers an inbound message with one
// attachment reaching an email-triggered script's event: Resend's message
// fetch names the attachment (id, filename, content type), the webhook
// builds event.attachments with a lazy Content, and the script's
// `await e.attachments[0].text()` fetches it through the attachment
// endpoint and its signed download URL.
func TestInboundEmailAttachmentsReachScript(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()

	token, err := newEmailToken()
	if err != nil {
		t.Fatalf("newEmailToken: %v", err)
	}
	const csv = "id,amount\n1,42\n"
	code := "async function main(e){ console.log(await e.attachments[0].text(), e.attachments[0].size) }"
	var scriptID int64
	if err := s.db.QueryRow(ctx,
		`INSERT INTO scripts (title, code, enabled, email_token, team_id) VALUES ($1, $2, true, $3, $4) RETURNING id`,
		"Attachment reader", code, token, teamOf(uid)).Scan(&scriptID); err != nil {
		t.Fatalf("create script: %v", err)
	}
	t.Cleanup(func() { _, _ = s.db.Exec(context.Background(), `DELETE FROM scripts WHERE id = $1`, scriptID) })

	emailID := fmt.Sprintf("em_test_attach_%d", time.Now().UnixNano())
	recipient := composeEmailAddress(token)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/download/att_1":
			// The signed download URL: bytes, no auth.
			_, _ = w.Write([]byte(csv))
			return
		case "/" + emailID + "/attachments/att_1":
			if got := req.Header.Get("Authorization"); got != "Bearer testkey" {
				t.Errorf("attachment Authorization = %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "att_1", "download_url": srv.URL + "/download/att_1"})
			return
		case "/" + emailID:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(receivedEmailMessage{
				From: "buyer@example.com", To: []string{recipient}, Subject: "Report", Text: "see attached",
				Attachments: []receivedMessageAttachment{{ID: "att_1", Filename: "report.csv", ContentType: "text/csv", Size: int64(len(csv))}},
			})
		default:
			t.Errorf("unexpected fetch path %q", req.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	oldURL := resendReceivingURL
	resendReceivingURL = srv.URL + "/"
	t.Cleanup(func() { resendReceivingURL = oldURL })
	t.Setenv("RESEND_API_KEY", "testkey")
	t.Setenv("RESEND_WEBHOOK_SECRET", inboundEmailTestWebhookSecret)

	rec := postSignedInboundEmail(t, s, emailID, recipient, "Report")
	if rec.Code != http.StatusOK {
		t.Fatalf("delivery: %d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["handled"] != true {
		t.Fatalf("delivery body: %s (%v)", rec.Body.String(), err)
	}
	runIDf, ok := resp["runId"].(float64)
	if !ok {
		t.Fatalf("no runId in response: %s", rec.Body.String())
	}
	runID := int64(runIDf)

	deadline := time.Now().Add(2 * time.Second)
	var log string
	for {
		var status string
		if err := s.db.QueryRow(ctx, `SELECT status, log FROM script_runs WHERE id = $1`, runID).Scan(&status, &log); err != nil {
			t.Fatalf("poll run: %v", err)
		}
		if status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not finish in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(log, csv) {
		t.Fatalf("log should contain the attachment's content: %q", log)
	}
	if !strings.Contains(log, strconv.Itoa(len(csv))) {
		t.Fatalf("log should contain the attachment's size: %q", log)
	}
}
