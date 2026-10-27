package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// oauthProvider is one service a connection can be granted by. Adding a
// provider is an entry in oauthProviders plus its two env vars — the server
// only obtains and refreshes tokens; calling the service's API is the code's
// job, with fetch.
type oauthProvider struct {
	ID   string
	Name string
	// env is the prefix of the provider's two variables, {env}_CLIENT_ID and
	// {env}_CLIENT_SECRET: the OAuth app the instance's owner registered.
	env      string
	AuthURL  string
	TokenURL string
	Scopes   []string
	// AuthParams are the provider's own additions to the consent URL — what
	// makes it hand back a refresh token.
	AuthParams map[string]string
	// account names who granted the connection, from the token response.
	account func(ctx context.Context, tok *oauthToken) (string, error)
}

// oauthProviders is every provider, in the order the page offers them.
//
// Google is granted the whole of Drive: the narrower drive.file reaches only
// files the app itself created, which cannot put a file in a folder the
// owner made by hand, and the Drive scope is also what the Sheets API takes.
//
// Both always ask which account to grant (Dropbox's force_reauthentication,
// Google's select_account): a workspace can hold one connection per account
// — yours and a partner's — and a browser already signed in to one would
// otherwise grant that one again without asking.
var oauthProviders = []*oauthProvider{
	{
		ID: "dropbox", Name: "Dropbox", env: "DROPBOX",
		AuthURL:    "https://www.dropbox.com/oauth2/authorize",
		TokenURL:   "https://api.dropboxapi.com/oauth2/token",
		AuthParams: map[string]string{"token_access_type": "offline", "force_reauthentication": "true"},
		account:    dropboxAccount,
	},
	{
		ID: "google", Name: "Google", env: "GOOGLE",
		AuthURL:    "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:   "https://oauth2.googleapis.com/token",
		Scopes:     []string{"openid", "email", "https://www.googleapis.com/auth/drive"},
		AuthParams: map[string]string{"access_type": "offline", "prompt": "consent select_account"},
		account:    googleAccount,
	},
}

func oauthProviderByID(id string) *oauthProvider {
	for _, p := range oauthProviders {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (p *oauthProvider) clientID() string     { return os.Getenv(p.env + "_CLIENT_ID") }
func (p *oauthProvider) clientSecret() string { return os.Getenv(p.env + "_CLIENT_SECRET") }

// configured reports whether the provider's OAuth app is set. A provider
// without one is simply not offered; CheckOAuthEnv refuses half a pair.
func (p *oauthProvider) configured() bool { return p.clientID() != "" && p.clientSecret() != "" }

// CheckOAuthEnv is the boot check for the providers' variables. Each pair is
// optional — a server that never connects Dropbox needs no Dropbox app — but
// one of the two without the other is a mistake, and fails the start.
func CheckOAuthEnv() error {
	for _, p := range oauthProviders {
		if (p.clientID() == "") != (p.clientSecret() == "") {
			return fmt.Errorf("%s_CLIENT_ID and %s_CLIENT_SECRET must be set together (or neither, to leave %s unoffered)", p.env, p.env, p.Name)
		}
	}
	return nil
}

// oauthRedirectURL is where every provider sends the browser back, and what
// has to be registered as the redirect URI in each provider's app. Built
// from BASE_URL, never the request.
func oauthRedirectURL() string { return baseURL() + "/api/connections/oauth/callback" }

// oauthToken is a token endpoint's answer, success or error.
type oauthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	IDToken      string `json:"id_token"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`

	received time.Time
}

func (t *oauthToken) expiresAt() time.Time {
	return t.received.Add(time.Duration(t.ExpiresIn) * time.Second)
}

var oauthHTTP = &http.Client{Timeout: 30 * time.Second}

// exchange posts a grant (an authorization code, or a refresh token) to the
// provider's token endpoint with the app's credentials. An answer without an
// access token or an expiry is an error, never a token of unknown lifetime.
func (p *oauthProvider) exchange(ctx context.Context, grant map[string]string) (*oauthToken, error) {
	form := url.Values{"client_id": {p.clientID()}, "client_secret": {p.clientSecret()}}
	for k, v := range grant {
		form.Set(k, v)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := oauthHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	tok := oauthToken{received: time.Now()}
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("%s answered %d with a body that is not JSON", p.Name, resp.StatusCode)
	}
	if tok.Error != "" {
		return nil, fmt.Errorf("%s refused: %s", p.Name, strings.TrimSpace(tok.Error+" "+tok.ErrorDesc))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d", p.Name, resp.StatusCode)
	}
	if tok.AccessToken == "" || tok.ExpiresIn <= 0 {
		return nil, fmt.Errorf("%s answered without an access token and its lifetime", p.Name)
	}
	return &tok, nil
}

// dropboxAccountURL is a var so a test can stand in for Dropbox.
var dropboxAccountURL = "https://api.dropboxapi.com/2/users/get_current_account"

// dropboxAccount asks Dropbox whose token this is (the token response
// carries only an opaque account id).
func dropboxAccount(ctx context.Context, tok *oauthToken) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dropboxAccountURL, strings.NewReader("null"))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := oauthHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Email string `json:"email"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Dropbox answered %d when asked for the account", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.Email == "" {
		return "", fmt.Errorf("Dropbox did not name the account")
	}
	return out.Email, nil
}

// googleAccount reads the email out of the id_token that came with the
// grant. Its signature is not checked: it arrived in the token endpoint's
// own TLS response, and it only labels the connection.
func googleAccount(_ context.Context, tok *oauthToken) (string, error) {
	parts := strings.Split(tok.IDToken, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("Google did not name the account")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("Google did not name the account")
	}
	var claims struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Email == "" {
		return "", fmt.Errorf("Google did not name the account")
	}
	return claims.Email, nil
}

// oauthStateTTL is how long a consent may take, start to callback.
const oauthStateTTL = 10 * time.Minute

// safeReturnPath reports whether p is a path on this site and nothing else:
// it becomes a redirect target, so "//evil.example" and "/\evil.example"
// (which browsers read as another host) are refused.
func safeReturnPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.ContainsAny(p, "\\\r\n")
}

// startConnectionOAuth handles POST /api/connections/oauth/start
// {provider, title} — a new connection — or {provider, connectionId} — a
// fresh grant for an existing one — with an optional `returnTo`, the path to
// land on once it is granted (default /connections). It answers {url}, the provider's consent
// page for the browser to go to; the connection is written only when the
// provider sends the browser back (finishConnectionOAuth).
func (s *Server) startConnectionOAuth(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider     string `json:"provider"`
		Title        string `json:"title"`
		ConnectionID int64  `json:"connectionId"`
		ReturnTo     string `json:"returnTo"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	p := oauthProviderByID(req.Provider)
	if p == nil {
		writeJSONError(w, http.StatusBadRequest, "unknown provider")
		return
	}
	if !p.configured() {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s is not configured on this server: set %s_CLIENT_ID and %s_CLIENT_SECRET", p.Name, p.env, p.env))
		return
	}
	if req.ReturnTo != "" && !safeReturnPath(req.ReturnTo) {
		writeJSONError(w, http.StatusBadRequest, "returnTo must be a path on this site")
		return
	}
	uid, tid := currentUser(r).ID, currentTeam(r)
	ctx := r.Context()

	var title string
	var connectionID *int64
	if req.ConnectionID != 0 {
		c, err := s.fetchConnection(ctx, tid, req.ConnectionID)
		if err != nil {
			writeErr(w, err)
			return
		}
		if c.Kind != "oauth" || c.Provider != p.ID {
			writeJSONError(w, http.StatusBadRequest, "this connection was not granted by "+p.Name)
			return
		}
		connectionID = &c.ID
	} else {
		var err error
		if title, err = validateConnectionTitle(req.Title); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		var taken bool
		if err := s.db.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM connections WHERE team_id = $1 AND title = $2)`, tid, title).Scan(&taken); err != nil {
			writeErr(w, err)
			return
		}
		if taken {
			writeJSONError(w, http.StatusConflict, "a connection with this title already exists")
			return
		}
	}

	state, err := newSecretToken()
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM connection_oauth_states WHERE expires_at < NOW()`); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.db.Exec(ctx, `
		INSERT INTO connection_oauth_states (state_hash, user_id, team_id, provider, title, connection_id, return_to, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		tokenHash(state), uid, tid, p.ID, title, connectionID, req.ReturnTo, time.Now().Add(oauthStateTTL)); err != nil {
		writeErr(w, err)
		return
	}

	q := url.Values{
		"client_id":     {p.clientID()},
		"redirect_uri":  {oauthRedirectURL()},
		"response_type": {"code"},
		"state":         {state},
	}
	if len(p.Scopes) > 0 {
		q.Set("scope", strings.Join(p.Scopes, " "))
	}
	for k, v := range p.AuthParams {
		q.Set(k, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": p.AuthURL + "?" + q.Encode()})
}

// finishConnectionOAuth handles GET /api/connections/oauth/callback, where
// the provider sends the browser after consent. It is the one /api/ GET that
// writes and the one that answers a redirect instead of JSON, because a
// browser navigation is what arrives: a failure lands on /connections with
// ?error= for that page to show, a success on the flow's `returnTo` (the
// page it was started from) or /connections.
//
// The `state` is its authorization: one-shot, ten minutes, and good only for
// the signed-in user who started the flow — so a callback URL replayed, or
// fed to another account, connects nothing. The connection is written into
// the team the flow was started for, while the user is still an editor of it
// (start is editor-only; a demotion in between voids the flow).
func (s *Server) finishConnectionOAuth(w http.ResponseWriter, r *http.Request) {
	fail := func(msg string) {
		http.Redirect(w, r, "/connections?error="+url.QueryEscape(msg), http.StatusFound)
	}
	ctx := r.Context()
	uid := currentUser(r).ID

	var (
		providerID, title, returnTo string
		connectionID                *int64
		tid                         int64
	)
	err := s.db.QueryRow(ctx, `
		DELETE FROM connection_oauth_states
		WHERE state_hash = $1 AND user_id = $2 AND expires_at > NOW()
		  AND team_id IN (SELECT team_id FROM team_members WHERE user_id = $2 AND role = 'editor')
		RETURNING provider, title, connection_id, return_to, team_id`,
		tokenHash(r.URL.Query().Get("state")), uid,
	).Scan(&providerID, &title, &connectionID, &returnTo, &tid)
	if errors.Is(err, pgx.ErrNoRows) {
		fail("That connection attempt has expired or was already used. Start it again.")
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	p := oauthProviderByID(providerID)
	if p == nil || !p.configured() {
		fail("That provider is not configured on this server.")
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		fail(p.Name + " did not grant access: " + strings.TrimSpace(e+" "+r.URL.Query().Get("error_description")))
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		fail(p.Name + " sent no authorization code.")
		return
	}

	tok, err := p.exchange(ctx, map[string]string{
		"grant_type": "authorization_code", "code": code, "redirect_uri": oauthRedirectURL(),
	})
	if err != nil {
		fail(err.Error())
		return
	}
	if tok.RefreshToken == "" {
		fail(p.Name + " granted access but no refresh token, so the connection could not outlive this hour.")
		return
	}
	account, err := p.account(ctx, tok)
	if err != nil {
		fail(err.Error())
		return
	}

	// A reconnect may come back as a different account than the one it
	// replaces. That is allowed — it may be the point — but every script
	// and dashboard naming the connection now reaches the new account, so
	// it is said, never done quietly: on the Connections page, where a
	// reconnect is started.
	sealedRefresh, err := sealSecret(tok.RefreshToken)
	if err != nil {
		writeErr(w, err)
		return
	}
	sealedAccess, err := sealSecret(tok.AccessToken)
	if err != nil {
		writeErr(w, err)
		return
	}
	var previous string
	if connectionID != nil {
		err = s.db.QueryRow(ctx, `
			WITH old AS (SELECT account FROM connections WHERE id = $5 AND team_id = $6 FOR UPDATE)
			UPDATE connections c SET secret = $1, access_token = $2, access_expires_at = $3, account = $4
			FROM old WHERE c.id = $5
			RETURNING old.account, c.title`,
			sealedRefresh, sealedAccess, tok.expiresAt(), account, *connectionID, tid).Scan(&previous, &title)
		if errors.Is(err, pgx.ErrNoRows) {
			fail("That connection was deleted while it was being reconnected.")
			return
		}
	} else {
		var id int64
		err = s.db.QueryRow(ctx, `
			INSERT INTO connections (team_id, title, kind, provider, secret, access_token, access_expires_at, account)
			VALUES ($1, $2, 'oauth', $3, $4, $5, $6, $7) RETURNING id`,
			tid, title, p.ID, sealedRefresh, sealedAccess, tok.expiresAt(), account).Scan(&id)
		if err == nil {
			err = linkNamedCode(ctx, s.db, connectionRef, tid, id, title)
		}
	}
	if isUniqueViolation(err) {
		fail("A connection with this title already exists.")
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if returnTo == "" {
		returnTo = "/connections"
	}
	if previous != "" && !strings.EqualFold(previous, account) {
		returnTo = "/connections?warning=" + url.QueryEscape(fmt.Sprintf(
			"%s now reaches %s, not %s as before: everything that uses it reaches the new account.",
			title, account, previous))
	}
	http.Redirect(w, r, returnTo, http.StatusFound)
}
