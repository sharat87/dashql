package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

const (
	resendURL = "https://api.resend.com/emails"

	// sendEmailTimeout bounds one call to Resend. Sending is a small JSON
	// POST; anything slower than this is a broken upstream, not a slow one.
	sendEmailTimeout = 15 * time.Second
)

// sendEmail delivers a plain-text email through Resend's HTTP API. The API
// key and sender address are read from the environment at call time (as the
// agent does with DEEPINFRA_API_KEY); both are also required at boot so a
// misconfigured deploy fails there rather than on the first signup. A non-2xx
// response is an error carrying Resend's status and body, which is where its
// `message` explains what was wrong.
func sendEmail(ctx context.Context, to, subject, text string) error {
	apiKey := os.Getenv("RESEND_API_KEY")
	if apiKey == "" {
		return fmt.Errorf("RESEND_API_KEY is not set")
	}
	from := os.Getenv("RESEND_FROM")
	if from == "" {
		return fmt.Errorf("RESEND_FROM is not set")
	}

	payload, err := json.Marshal(map[string]any{
		"from":    from,
		"to":      []string{to},
		"subject": subject,
		"text":    text,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, resendURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	client := &http.Client{Timeout: sendEmailTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("sending email: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("reading email API response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("email API returned %d: %s", resp.StatusCode, body)
	}
	return nil
}

// requestBaseURL is the origin to build emailed links against, taken from
// the request itself: https when the request arrived over TLS (directly or
// via a proxy setting X-Forwarded-Proto), and whatever Host the client used.
func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// sendVerificationEmail issues a fresh verify token for the user (replacing
// any outstanding one) and mails the link. Shared by signup and
// resend-verification.
func (s *Server) sendVerificationEmail(r *http.Request, userID int64, email string) error {
	token, err := s.issueEmailToken(r.Context(), userID, purposeVerify)
	if err != nil {
		return err
	}
	link := requestBaseURL(r) + "/verify?token=" + token
	return sendEmail(r.Context(), email, "Verify your DashQL email",
		"Click to verify your email address and finish setting up DashQL:\n\n"+
			link+"\n\n"+
			"This link expires in 24 hours. If you didn't sign up, ignore this email.")
}

// sendResetEmail issues a fresh reset token for the user (replacing any
// outstanding one) and mails the link.
func (s *Server) sendResetEmail(r *http.Request, userID int64, email string) error {
	token, err := s.issueEmailToken(r.Context(), userID, purposeReset)
	if err != nil {
		return err
	}
	link := requestBaseURL(r) + "/reset?token=" + token
	return sendEmail(r.Context(), email, "Reset your DashQL password",
		"Click to choose a new DashQL password:\n\n"+
			link+"\n\n"+
			"This link expires in 1 hour. If you didn't ask for this, ignore this email — your password is unchanged.")
}
