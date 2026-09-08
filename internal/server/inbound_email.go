package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"os"
	"strings"
	"time"

	"dashql/internal/jsrun"
)

// inboundEmailPath is the webhook endpoint Resend POSTs to for the
// `email.received` event. It is public and unauthenticated by session —
// its only authorization is the Svix signature below — so it is whitelisted
// in both the CSRF check (hardening.go) and the session gate (server.go)
// the same way the key-authed /api/q/ path is.
const inboundEmailPath = "/api/inbound/email"

// inboundEmailDomain is the domain Resend delivers inbound mail to. Every
// script's address is {token}@inboundEmailDomain. Hardcoded on purpose: this
// is a single deployment's fixed domain, not a per-install knob.
const inboundEmailDomain = "in.sharats.me"

// newEmailToken mints the random local-part for a script's inbound address:
// 24 random bytes, base36-encoded. Base36 stays within [0-9a-z], which every
// mailer handles unambiguously; hex would be longer for the same entropy and
// base64 injects `-`/`_` (or case) that older mailers can mangle.
func newEmailToken() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	// Left-pad so every token is the same width even when the leading bytes are
	// small. Base36 of 24 bytes needs at most ceil(192·log36(2)) = 38 chars;
	// leading zeros are legal in a local-part, so a fixed width keeps every
	// address the same shape.
	s := new(big.Int).SetBytes(b[:]).Text(36)
	if pad := 38 - len(s); pad > 0 {
		s = strings.Repeat("0", pad) + s
	}
	return s, nil
}

// composeEmailAddress joins a token to the fixed inbound domain. The domain is
// compiled into the binary, never stored: `scripts.email_token` holds only the
// raw token, and the domain is applied at read time.
func composeEmailAddress(token string) string {
	return token + "@" + inboundEmailDomain
}

// receivedEmail is the `email.received` webhook payload. It is metadata only:
// the message body lives behind GET /emails/receiving/{email_id}
// (fetchReceivedEmail below), fetched only after the message has been
// verified and resolved to a real script.
type receivedEmail struct {
	Type string            `json:"type"`
	Data receivedEmailData `json:"data"`
}

type receivedEmailData struct {
	EmailID     string               `json:"email_id"`
	From        string               `json:"from"`
	To          []string             `json:"to"`
	Subject     string               `json:"subject"`
	Attachments []receivedAttachment `json:"attachments"`
}

type receivedAttachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
}

// inboundEmailHandler handles POST /api/inbound/email. Order matters and is
// deliberate:
//  1. Verify the Svix signature against the raw body — anything unsigned or
//     wrong is refused. Until this passes, nothing is trusted.
//  2. Drop on any event type other than email.received.
//  3. Resolve the recipient local-part to a script; no match is a quiet 204.
//  4. Fetch the body, then claim the email_id for dedupe, then start the run.
//     The claim comes only after a successful fetch, so a failed fetch is a
//     500 with the email left unclaimed — Resend's retry can fetch it again.
func (s *Server) inboundEmailHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "reading body")
		return
	}
	if !verifySvixSignature(raw, r.Header.Get("svix-id"), r.Header.Get("svix-timestamp"), r.Header.Get("svix-signature")) {
		writeJSONError(w, http.StatusUnauthorized, "invalid signature")
		return
	}

	var ev receivedEmail
	if err := json.Unmarshal(raw, &ev); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad payload")
		return
	}
	// Log the metadata of every verified delivery so a dropped webhook is
	// diagnosable from the server log (the response body stays quiet below).
	log.Printf("inbound email: type=%q email_id=%q to=%v", ev.Type, ev.Data.EmailID, ev.Data.To)
	if ev.Type != "email.received" {
		// Other event types (delivered, bounced, …) are not ours to act on.
		writeJSON(w, http.StatusOK, map[string]any{"type": ev.Type, "handled": false})
		return
	}

	sc, ok := s.resolveEmailScript(r.Context(), ev.Data.To)
	if !ok {
		// No script owns this address (unknown token, disabled, another
		// user's). Quiet success: Resend considers it delivered and we leak
		// nothing about which tokens exist — but log it so the owner can see
		// the near miss.
		log.Printf("inbound email %q: no script matches recipients %v", ev.Data.EmailID, ev.Data.To)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// The message matched a script, so now (and only now) pay for the body
	// fetch and the run.
	body, err := s.fetchReceivedEmail(r.Context(), ev.Data.EmailID)
	if err != nil {
		// This is our own outbound failure (misconfigured RESEND_API_KEY, a
		// transient Resend outage, …), not a client error — surface it as a
		// 500 so Resend retries the delivery instead of treating it as
		// handled or as the requester's fault.
		log.Printf("inbound email %s: fetching body: %v", ev.Data.EmailID, err)
		writeJSONError(w, http.StatusInternalServerError, "fetching email body")
		return
	}

	// Dedupe: any repeat of this email_id is a retry we must not re-run. This
	// is claimed only after the body fetch succeeds, so a failed fetch (e.g. a
	// wrong key) returns 500 unclaimed and Resend's retry can fetch it again
	// rather than hitting a 204 duplicate forever. The receipt also records
	// the envelope and the script, so the run it starts can be traced back to
	// its message later (get_script_runs / get_email in the agent).
	if !s.claimInboundEmail(r.Context(), ev.Data, sc.ID) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	event := &jsrun.Event{Type: "email", EmailFrom: ev.Data.From, EmailTo: ev.Data.To, EmailSubject: ev.Data.Subject, EmailText: body.Text, EmailHTML: body.HTML}
	for _, a := range ev.Data.Attachments {
		event.EmailAttachments = append(event.EmailAttachments, jsrun.EmailAttachment{
			Filename:    a.Filename,
			ContentType: a.ContentType,
		})
	}

	run, err := s.startScriptRun(r.Context(), sc.ID, "email")
	if err != nil {
		log.Printf("inbound email %s: start run: %v", ev.Data.EmailID, err)
		writeJSONError(w, http.StatusInternalServerError, "starting run")
		return
	}
	// Link the receipt to its run. Best effort after the fact: the run is
	// already the thing that matters, and a receipt without a run_id reads
	// the same as one whose run has since been pruned.
	if _, err := s.db.Exec(r.Context(), `UPDATE inbound_emails SET run_id = $1 WHERE email_id = $2`, run.ID, ev.Data.EmailID); err != nil {
		log.Printf("inbound email %s: linking run %d: %v", ev.Data.EmailID, run.ID, err)
	}
	opts := s.scriptOptions(sc.UserID, sc.ID, jsrun.DefaultLimits, event)
	go s.finishScriptRun(context.Background(), run, sc.Code, opts)

	writeJSON(w, http.StatusOK, map[string]any{"scriptFound": true, "handled": true, "runId": run.ID})
}

// verifySvixSignature checks the webhook's Svix signature over the raw body.
// The scheme is base64(HMAC-SHA256("{id}.{timestamp}.{body}", whsec_…)); the
// signature header may carry several space-separated `v1,…` signatures (from
// secret rotation) and any match is valid. A missing or stale timestamp
// (>5 min skew) is rejected here rather than further in.
func verifySvixSignature(raw []byte, id, timestamp, signature string) bool {
	secret := os.Getenv("RESEND_WEBHOOK_SECRET")
	if secret == "" {
		return false
	}
	if id == "" || timestamp == "" || signature == "" {
		return false
	}
	// A subset of Svix's own tolerance: refuse timestamps more than 5 minutes
	// off so a captured-but-valid signature can't be replayed forever.
	var ts int64
	if _, err := fmt.Sscanf(timestamp, "%d", &ts); err != nil {
		return false
	}
	skew := time.Now().Unix() - ts
	if skew < -5*60 || skew > 5*60 {
		return false
	}
	signed := id + "." + timestamp + "." + string(raw)
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(signed))
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	for _, part := range strings.Split(signature, " ") {
		part = strings.TrimSpace(part)
		// Strip a "v1," version prefix if present.
		if i := strings.IndexByte(part, ','); i >= 0 {
			part = part[i+1:]
		}
		if hmac.Equal([]byte(part), []byte(expected)) {
			return true
		}
	}
	return false
}

// claimInboundEmail records an email_id as handled, with the envelope and
// the script it resolved to. The INSERT's UNIQUE constraint means the first
// delivery wins and every retry (same email_id) returns false — atomic across
// processes, and correct across restarts.
func (s *Server) claimInboundEmail(ctx context.Context, ev receivedEmailData, scriptID int64) bool {
	if ev.EmailID == "" {
		return false
	}
	to := ev.To
	if to == nil {
		to = []string{}
	}
	_, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject) VALUES ($1, $2, $3, $4, $5)`,
		ev.EmailID, scriptID, ev.From, to, ev.Subject)
	return err == nil
}

// resolveEmailScript maps a recipient list to the script whose email address
// matched. Resend hands back the delivered address (including the catch-all
// domain); the local-part is the token. Unmatched tokens, disabled scripts,
// and other users' scripts are all "no match" — indistinguishable on purpose.
func (s *Server) resolveEmailScript(ctx context.Context, to []string) (inboundScript, bool) {
	for _, addr := range to {
		token, ok := emailLocalPart(addr)
		if !ok {
			continue
		}
		var sc inboundScript
		err := s.db.QueryRow(ctx,
			`SELECT id, user_id, code FROM scripts
			 WHERE email_token = $1 AND enabled`, token).Scan(&sc.ID, &sc.UserID, &sc.Code)
		if err == nil {
			return sc, true
		}
	}
	return inboundScript{}, false
}

type inboundScript struct {
	ID     int64
	UserID int64
	Code   string
}

// emailLocalPart extracts the local-part (before '@') from an address,
// lower-cased. Tokens are generated base36, so this compares cleanly.
func emailLocalPart(addr string) (string, bool) {
	addr = strings.TrimSpace(addr)
	i := strings.IndexByte(addr, '@')
	if i <= 0 {
		return "", false
	}
	return addr[:i], true
}

// resendReceivingURL is the base of Resend's Receiving API; the email id is
// appended. A var so tests can point it at a local server.
var resendReceivingURL = "https://api.resend.com/emails/receiving/"

// receivedEmailMessage is the body of GET /emails/receiving/{email_id}: the
// stored message. Only the fields the run and the agent use are decoded;
// Resend also returns cc/bcc/reply_to, headers and a raw download link.
type receivedEmailMessage struct {
	ID          string                      `json:"id"`
	From        string                      `json:"from"`
	To          []string                    `json:"to"`
	Subject     string                      `json:"subject"`
	CreatedAt   string                      `json:"created_at"`
	Text        string                      `json:"text"` // null in the API when the message has no plain-text part
	HTML        string                      `json:"html"`
	Attachments []receivedMessageAttachment `json:"attachments"`
}

type receivedMessageAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// fetchReceivedEmail retrieves a message from Resend's Receiving API. The
// caller is responsible for having established that the email belongs to
// whoever is asking (the webhook resolved its recipient to a script; the
// agent's get_email checks the receipt against the user's scripts).
func (s *Server) fetchReceivedEmail(ctx context.Context, emailID string) (*receivedEmailMessage, error) {
	apiKey := os.Getenv("RESEND_API_KEY")
	if apiKey == "" {
		return nil, fmt.Errorf("RESEND_API_KEY is not set")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resendReceivingURL+emailID, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	client := &http.Client{Timeout: sendEmailTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("receiving API returned %d: %s", resp.StatusCode, body)
	}
	var out receivedEmailMessage
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
