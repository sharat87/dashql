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

	"github.com/jackc/pgx/v5"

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
//  3. Resolve the recipient local-part to a script. No match, or a disabled
//     script, is a quiet 204 — but the receipt is still written (with
//     `skipped` saying why), so the near miss is visible from the database.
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
		// No script owns this address (unknown or regenerated token). Quiet
		// success: Resend considers it delivered and we leak nothing about
		// which tokens exist — but record it, so the owner (and the agent's
		// get_inbound_emails) can see the near miss.
		log.Printf("inbound email %q: no script matches recipients %v", ev.Data.EmailID, ev.Data.To)
		s.claimInboundEmail(r.Context(), ev.Data, nil, skippedNoScript)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !sc.Enabled {
		// The address is real but the script is paused: same quiet 204, and
		// the receipt names the script so its page and the agent show the
		// mail that arrived while it was off.
		log.Printf("inbound email %q: script %d is disabled", ev.Data.EmailID, sc.ID)
		s.claimInboundEmail(r.Context(), ev.Data, &sc.ID, skippedDisabled)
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
		// handled or as the requester's fault. The receipt records the
		// failure meanwhile, and a later successful delivery replaces it.
		log.Printf("inbound email %s: fetching body: %v", ev.Data.EmailID, err)
		s.recordInboundFetchFailure(r.Context(), ev.Data, sc.ID, err)
		writeJSONError(w, http.StatusInternalServerError, "fetching email body")
		return
	}

	// Dedupe: any repeat of this email_id is a retry we must not re-run. This
	// is claimed only after the body fetch succeeds, so a failed fetch (e.g. a
	// wrong key) returns 500 unclaimed and Resend's retry can fetch it again
	// rather than hitting a 204 duplicate forever. The receipt also records
	// the envelope and the script, so the run it starts can be traced back to
	// its message later (get_script_runs / get_email in the agent).
	if !s.claimInboundEmail(r.Context(), ev.Data, &sc.ID, "") {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	event := &jsrun.Event{Type: "email", EmailFrom: ev.Data.From, EmailTo: ev.Data.To, EmailSubject: ev.Data.Subject, EmailText: body.Text, EmailHTML: body.HTML}
	event.EmailAttachments = s.messageAttachments(ev.Data.EmailID, body.Attachments)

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
	go s.recordScriptRun(run, jsrun.RunScript(context.Background(), sc.Code, opts))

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

// Why a receipt did not run a script (inbound_emails.skipped); "" means it did.
const (
	skippedDisabled = "script disabled"
	skippedNoScript = "no script has this address"
	// skippedFetchFailed prefixes a receipt whose body could not be fetched
	// from Resend. It is a placeholder, not a claim: Resend retries the
	// delivery, and the retry's claim replaces it (claimInboundEmail).
	skippedFetchFailed = "body fetch failed"
)

// unownedReceiptsKept bounds receipts with no script (skippedNoScript): a
// catch-all domain can be sent anything, so only the newest are kept.
const unownedReceiptsKept = 100

// claimInboundEmail records an email_id as handled, with the envelope, the
// script it resolved to (nil when none did) and why it was skipped, if it
// was. The INSERT's UNIQUE constraint means the first delivery wins and every
// retry (same email_id) returns false — atomic across processes, and correct
// across restarts.
func (s *Server) claimInboundEmail(ctx context.Context, ev receivedEmailData, scriptID *int64, skipped string) bool {
	if ev.EmailID == "" {
		return false
	}
	to := ev.To
	if to == nil {
		to = []string{}
	}
	// A fetch-failure placeholder for this email_id yields to the claim; any
	// other existing receipt (the message already ran, or was skipped) makes
	// this a duplicate.
	tag, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject, skipped) VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (email_id) DO UPDATE SET script_id = EXCLUDED.script_id, sender = EXCLUDED.sender,
		   recipients = EXCLUDED.recipients, subject = EXCLUDED.subject, skipped = EXCLUDED.skipped, received_at = NOW()
		 WHERE inbound_emails.skipped LIKE $7`,
		ev.EmailID, scriptID, ev.From, to, ev.Subject, skipped, skippedFetchFailed+"%")
	if err != nil || tag.RowsAffected() == 0 {
		return false
	}
	if scriptID == nil {
		if _, err := s.db.Exec(ctx,
			`DELETE FROM inbound_emails WHERE script_id IS NULL AND id NOT IN
			 (SELECT id FROM inbound_emails WHERE script_id IS NULL ORDER BY id DESC LIMIT $1)`, unownedReceiptsKept); err != nil {
			log.Printf("inbound email %s: pruning unowned receipts: %v", ev.EmailID, err)
		}
	}
	return true
}

// recordInboundFetchFailure leaves a placeholder receipt for a message whose
// body Resend would not hand over, so the arrival is visible while the
// retries run. It never overwrites a real receipt, and claimInboundEmail
// replaces it when a retry succeeds.
func (s *Server) recordInboundFetchFailure(ctx context.Context, ev receivedEmailData, scriptID int64, cause error) {
	to := ev.To
	if to == nil {
		to = []string{}
	}
	_, err := s.db.Exec(ctx,
		`INSERT INTO inbound_emails (email_id, script_id, sender, recipients, subject, skipped) VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (email_id) DO UPDATE SET skipped = EXCLUDED.skipped, received_at = NOW()
		 WHERE inbound_emails.skipped LIKE $7`,
		ev.EmailID, scriptID, ev.From, to, ev.Subject, skippedFetchFailed+": "+cause.Error(), skippedFetchFailed+"%")
	if err != nil {
		log.Printf("inbound email %s: recording fetch failure: %v", ev.EmailID, err)
	}
}

// InboundEmail is a receipt as the script page and the agent see it: the
// envelope, why it was skipped (if it was), and the run it started while
// that run still exists.
type InboundEmail struct {
	ID         string    `json:"id"`
	From       string    `json:"from"`
	To         []string  `json:"to"`
	Subject    string    `json:"subject"`
	ReceivedAt time.Time `json:"receivedAt"`
	Skipped    string    `json:"skipped"`
	Run        *RunRef   `json:"run,omitempty"`
}

// RunRef points at a run from its receipt.
type RunRef struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

// inboundEmailReceiptRows is the receipt query's shape, shared by the two
// readers below. The run's status comes along so a receipt can say what
// happened without a second query.
const inboundEmailReceiptRows = `SELECT e.email_id, e.sender, e.recipients, e.subject, e.received_at, e.skipped, e.run_id, r.status
	 FROM inbound_emails e LEFT JOIN script_runs r ON r.id = e.run_id`

func scanInboundEmail(rows pgx.Rows) (InboundEmail, error) {
	var e InboundEmail
	var runID *int64
	var status *string
	if err := rows.Scan(&e.ID, &e.From, &e.To, &e.Subject, &e.ReceivedAt, &e.Skipped, &runID, &status); err != nil {
		return e, err
	}
	if e.To == nil {
		e.To = []string{}
	}
	if runID != nil && status != nil {
		e.Run = &RunRef{ID: *runID, Status: *status}
	}
	return e, nil
}

// listInboundEmails reads a script's receipts (scriptID set) or the
// receipts that matched no script at all (scriptID nil), newest first.
func (s *Server) listInboundEmails(ctx context.Context, scriptID *int64, limit int) ([]InboundEmail, error) {
	rows, err := s.db.Query(ctx,
		inboundEmailReceiptRows+` WHERE ($1::bigint IS NULL AND e.script_id IS NULL) OR e.script_id = $1 ORDER BY e.id DESC LIMIT $2`,
		scriptID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InboundEmail{}
	for rows.Next() {
		e, err := scanInboundEmail(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// inboundEmailsForRuns finds the message behind each email-triggered run,
// keyed by run id. Runs without a receipt — scheduled, manual, or one whose
// receipt predates migration 034 — are simply absent.
func (s *Server) inboundEmailsForRuns(ctx context.Context, runIDs []int64) (map[int64]*InboundEmail, error) {
	out := map[int64]*InboundEmail{}
	if len(runIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, inboundEmailReceiptRows+` WHERE e.run_id = ANY($1)`, runIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanInboundEmail(rows)
		if err != nil {
			return nil, err
		}
		out[e.Run.ID] = &e
	}
	return out, rows.Err()
}

// resolveEmailScript maps a recipient list to the script whose email address
// matched, enabled or not (the caller decides what a disabled one means).
// Resend hands back the delivered address (including the catch-all domain);
// the local-part is the token.
func (s *Server) resolveEmailScript(ctx context.Context, to []string) (inboundScript, bool) {
	for _, addr := range to {
		token, ok := emailLocalPart(addr)
		if !ok {
			continue
		}
		var sc inboundScript
		err := s.db.QueryRow(ctx,
			`SELECT id, user_id, code, enabled FROM scripts WHERE email_token = $1`, token).Scan(&sc.ID, &sc.UserID, &sc.Code, &sc.Enabled)
		if err == nil {
			return sc, true
		}
	}
	return inboundScript{}, false
}

type inboundScript struct {
	ID      int64
	UserID  int64
	Code    string
	Enabled bool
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
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// inboundAttachmentMax bounds one attachment's content as handed to a
// script or the agent.
const inboundAttachmentMax = 10 << 20

// messageAttachments turns a fetched message's attachment list into the
// event's, each with its content fetched on demand (Resend hands out a
// signed download URL per attachment; the bytes are read from that).
func (s *Server) messageAttachments(emailID string, atts []receivedMessageAttachment) []jsrun.EmailAttachment {
	out := make([]jsrun.EmailAttachment, 0, len(atts))
	for _, a := range atts {
		a := a
		out = append(out, jsrun.EmailAttachment{
			Filename: a.Filename, ContentType: a.ContentType, Size: a.Size,
			Content: func(ctx context.Context) ([]byte, error) {
				return s.fetchReceivedAttachment(ctx, emailID, a.ID)
			},
		})
	}
	return out
}

// fetchReceivedAttachment downloads one attachment of a received message:
// GET /emails/receiving/{email}/attachments/{id} answers with a signed
// download_url, and the bytes come from there, capped at
// inboundAttachmentMax.
func (s *Server) fetchReceivedAttachment(ctx context.Context, emailID, attachmentID string) ([]byte, error) {
	apiKey := os.Getenv("RESEND_API_KEY")
	if apiKey == "" {
		return nil, fmt.Errorf("RESEND_API_KEY is not set")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resendReceivingURL+emailID+"/attachments/"+attachmentID, nil)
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
	meta, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("attachment API returned %d: %s", resp.StatusCode, meta)
	}
	var info struct {
		DownloadURL string `json:"download_url"`
	}
	if err := json.Unmarshal(meta, &info); err != nil {
		return nil, err
	}
	if info.DownloadURL == "" {
		return nil, fmt.Errorf("attachment API returned no download_url")
	}
	dreq, err := http.NewRequestWithContext(ctx, http.MethodGet, info.DownloadURL, nil)
	if err != nil {
		return nil, err
	}
	dresp, err := client.Do(dreq)
	if err != nil {
		return nil, err
	}
	defer dresp.Body.Close()
	if dresp.StatusCode < 200 || dresp.StatusCode > 299 {
		return nil, fmt.Errorf("attachment download returned %d", dresp.StatusCode)
	}
	content, err := io.ReadAll(io.LimitReader(dresp.Body, inboundAttachmentMax+1))
	if err != nil {
		return nil, err
	}
	if len(content) > inboundAttachmentMax {
		return nil, fmt.Errorf("attachment is larger than %d bytes", inboundAttachmentMax)
	}
	return content, nil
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
