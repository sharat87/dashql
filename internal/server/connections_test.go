package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"dashql/internal/jsrun"
)

func doConn(t *testing.T, s *Server, uid int64, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest(method, path, &buf), uid)
	if path == "/api/connections" {
		s.routeConnections(rec, req)
	} else {
		s.routeConnectionDetail(rec, req)
	}
	return rec
}

func connID(t *testing.T, rec *httptest.ResponseRecorder) int64 {
	t.Helper()
	var out struct {
		Connection Connection `json:"connection"`
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Connection.ID
}

// TestKeyConnection covers a pasted key end to end: it is never in a
// response, a script reads it by title, a printed, thrown or returned copy
// is scrubbed, the link rows drive the delete guard, and a rename rewrites
// the tag in the code.
func TestKeyConnection(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	const key = "sk-live-0123456789"

	if rec := doConn(t, s, uid, http.MethodPost, "/api/connections", map[string]string{"title": "Conv", "secret": "short"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("short key: want 400, got %d", rec.Code)
	}
	if rec := doConn(t, s, uid, http.MethodPost, "/api/connections", map[string]string{"title": "a`b", "secret": key}); rec.Code != http.StatusBadRequest {
		t.Fatalf("backtick title: want 400, got %d", rec.Code)
	}
	rec := doConn(t, s, uid, http.MethodPost, "/api/connections", map[string]string{"title": "Conv", "secret": key})
	id := connID(t, rec)
	if strings.Contains(rec.Body.String(), key) {
		t.Fatalf("create response carries the key: %s", rec.Body.String())
	}
	if rec := doConn(t, s, uid, http.MethodPost, "/api/connections", map[string]string{"title": "Conv", "secret": key}); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate title: want 409, got %d", rec.Code)
	}
	if rec := doConn(t, s, uid, http.MethodGet, "/api/connections", nil); strings.Contains(rec.Body.String(), key) {
		t.Fatalf("list carries the key: %s", rec.Body.String())
	}

	code := "async function main() {\n" +
		"  const k = await connection`Conv`.token()\n" +
		"  console.log('key is ' + k)\n" +
		"  return {len: k.length, echo: [k]}\n" +
		"}"
	sc, err := s.saveScript(ctx, teamOf(uid), &Script{Title: "uses conn " + testSlug(t), Code: code})
	if err != nil {
		t.Fatalf("insert script: %v", err)
	}
	res := jsrun.RunScript(ctx, sc.Code, s.scriptOptions(teamOf(uid), sc.ID, jsrun.DefaultLimits, nil))
	if res.Err != nil {
		t.Fatalf("run: %v", res.Err)
	}
	if res.Log != "key is [connection Conv]\n" {
		t.Fatalf("log = %q", res.Log)
	}
	out, _ := json.Marshal(res.Value)
	if string(out) != `{"echo":["[connection Conv]"],"len":18}` {
		t.Fatalf("result = %s", out)
	}
	res = jsrun.RunScript(ctx, "async function main() { throw new Error('bad ' + await connection`Conv`.token()) }",
		s.scriptOptions(teamOf(uid), sc.ID, jsrun.DefaultLimits, nil))
	if res.Err == nil || strings.Contains(res.Err.Error(), key) || !strings.Contains(res.Err.Error(), "[connection Conv]") {
		t.Fatalf("error not scrubbed: %v", res.Err)
	}
	res = jsrun.RunScript(ctx, "async function main() { await connection`Nope`.token() }", s.scriptOptions(teamOf(uid), sc.ID, jsrun.DefaultLimits, nil))
	if res.Err == nil || !strings.Contains(res.Err.Error(), `no connection titled "Nope"`) {
		t.Fatalf("unknown title: %v", res.Err)
	}

	if rec := doConn(t, s, uid, http.MethodDelete, "/api/connections/"+jsonNumber(id), nil); rec.Code != http.StatusConflict {
		t.Fatalf("delete in use: want 409, got %d %s", rec.Code, rec.Body.String())
	}
	// A rename keeps the key (blank secret) and rewrites the tag.
	connID(t, doConn(t, s, uid, http.MethodPut, "/api/connections/"+jsonNumber(id), map[string]string{"title": "Converter"}))
	got, err := s.fetchScript(ctx, teamOf(uid), sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Code, "connection`Converter`") {
		t.Fatalf("code not rewritten: %s", got.Code)
	}
	tok, err := connectionProvider{s: s, teamID: teamOf(uid)}.Token(ctx, "Converter")
	if err != nil || tok != key {
		t.Fatalf("token after rename = %q, %v", tok, err)
	}

	// Another user cannot reach it, by id or by title.
	_, other := newTestAgentServer(t)
	if rec := doConn(t, s, other, http.MethodGet, "/api/connections/"+jsonNumber(id), nil); rec.Code != http.StatusNotFound {
		t.Fatalf("other user's get: want 404, got %d", rec.Code)
	}
	if _, err := (connectionProvider{s: s, teamID: teamOf(other)}).Token(ctx, "Converter"); err == nil {
		t.Fatal("other user resolved the connection by title")
	}

	if _, err := s.db.Exec(ctx, `DELETE FROM scripts WHERE id = $1`, sc.ID); err != nil {
		t.Fatal(err)
	}
	if rec := doConn(t, s, uid, http.MethodDelete, "/api/connections/"+jsonNumber(id), nil); rec.Code != http.StatusOK {
		t.Fatalf("delete unused: %d %s", rec.Code, rec.Body.String())
	}
}

// TestOAuthConnection drives the consent flow against a stand-in provider:
// start → callback creates the connection, a state is one-shot and bound to
// its user, and an expired access token is refreshed once and cached.
func TestOAuthConnection(t *testing.T) {
	s, uid := newTestAgentServer(t)
	ctx := context.Background()
	t.Setenv("BASE_URL", "https://dash.example")
	t.Setenv("GOOGLE_CLIENT_ID", "cid")
	t.Setenv("GOOGLE_CLIENT_SECRET", "csecret")

	idTokenFor := func(email string) string {
		return "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"`+email+`"}`)) + ".s"
	}
	idToken := idTokenFor("me@example.com")
	var refreshes int
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("client_id") != "cid" || r.Form.Get("client_secret") != "csecret" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "the-code" || r.Form.Get("redirect_uri") != "https://dash.example/api/connections/oauth/callback" {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"invalid_grant","error_description":"bad code"}`))
				return
			}
			w.Write([]byte(`{"access_token":"at-1","refresh_token":"rt-1","expires_in":3600,"id_token":"` + idToken + `"}`))
		case "refresh_token":
			if r.Form.Get("refresh_token") != "rt-1" {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			refreshes++
			w.Write([]byte(`{"access_token":"at-2","expires_in":3600}`))
		}
	}))
	defer provider.Close()
	g := oauthProviderByID("google")
	oldURL := g.TokenURL
	g.TokenURL = provider.URL
	defer func() { g.TokenURL = oldURL }()

	start := func(user int64) string {
		t.Helper()
		rec := doConn(t, s, user, http.MethodPost, "/api/connections/oauth/start", map[string]any{"provider": "google", "title": "Drive"})
		if rec.Code != http.StatusOK {
			t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
		}
		var out struct{ URL string }
		json.Unmarshal(rec.Body.Bytes(), &out)
		u, err := url.Parse(out.URL)
		if err != nil || u.Host != "accounts.google.com" || u.Query().Get("access_type") != "offline" ||
			u.Query().Get("prompt") != "consent select_account" ||
			u.Query().Get("redirect_uri") != "https://dash.example/api/connections/oauth/callback" {
			t.Fatalf("consent url = %q", out.URL)
		}
		return u.Query().Get("state")
	}
	callback := func(user int64, q string) string {
		t.Helper()
		rec := doConn(t, s, user, http.MethodGet, "/api/connections/oauth/callback?"+q, nil)
		if rec.Code != http.StatusFound {
			t.Fatalf("callback: %d %s", rec.Code, rec.Body.String())
		}
		return rec.Header().Get("Location")
	}

	if rec := doConn(t, s, uid, http.MethodPost, "/api/connections/oauth/start", map[string]any{"provider": "dropbox", "title": "D"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unconfigured provider: want 400, got %d", rec.Code)
	}

	// Another user cannot spend this user's state, and a denied consent
	// connects nothing.
	_, other := newTestAgentServer(t)
	state := start(uid)
	if loc := callback(other, "code=the-code&state="+state); !strings.HasPrefix(loc, "/connections?error=") {
		t.Fatalf("other user's callback went to %q", loc)
	}
	if loc := callback(uid, "error=access_denied&state="+state); !strings.Contains(loc, "access_denied") {
		t.Fatalf("denied consent went to %q", loc)
	}
	if loc := callback(uid, "code=the-code&state="+state); !strings.HasPrefix(loc, "/connections?error=") {
		t.Fatalf("a spent state was accepted: %q", loc)
	}

	if loc := callback(uid, "code=the-code&state="+start(uid)); loc != "/connections" {
		t.Fatalf("callback went to %q", loc)
	}

	// The agent's card: refused while the title exists or the provider is
	// not configured, otherwise shown — and a connect started from a page
	// comes back to it, but never to another site.
	tg := &threadTarget{s: s, teamID: teamOf(uid), userID: uid}
	for args, want := range map[*map[string]any]string{
		{"title": "Drive", "provider": "google"}:     "already exists",
		{"title": "Box", "provider": "dropbox"}:      "error: Dropbox is not configured",
		{"title": "Sheets", "provider": "google"}:    "is now shown to the user",
		{"title": "CloudConvert", "provider": "key"}: "is now shown to the user",
		{"title": "X", "provider": "slack"}:          "error: provider must be",
	} {
		if got := tg.execute(ctx, threadCall("c", "request_connection", *args)); !strings.Contains(got, want) {
			t.Fatalf("request_connection %v = %q, want %q", *args, got, want)
		}
	}
	for _, bad := range []string{"//evil.example", "https://evil.example", "/\\evil.example"} {
		rec := doConn(t, s, uid, http.MethodPost, "/api/connections/oauth/start", map[string]any{"provider": "google", "title": "Sheets", "returnTo": bad})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("returnTo %q: want 400, got %d", bad, rec.Code)
		}
	}
	rec := doConn(t, s, uid, http.MethodPost, "/api/connections/oauth/start", map[string]any{"provider": "google", "title": "Sheets", "returnTo": "/scripts/4/edit?x=1"})
	var started struct{ URL string }
	json.Unmarshal(rec.Body.Bytes(), &started)
	su, _ := url.Parse(started.URL)
	if loc := callback(uid, "code=the-code&state="+su.Query().Get("state")); loc != "/scripts/4/edit?x=1" {
		t.Fatalf("callback with returnTo went to %q", loc)
	}
	list, err := s.teamConnections(ctx, teamOf(uid))
	if err != nil || len(list) != 2 || list[0].Kind != "oauth" || list[0].Provider != "google" || list[0].Account != "me@example.com" {
		t.Fatalf("connections = %+v, %v", list, err)
	}

	p := connectionProvider{s: s, teamID: teamOf(uid)}
	if tok, err := p.Token(ctx, "Drive"); err != nil || tok != "at-1" {
		t.Fatalf("fresh token = %q, %v", tok, err)
	}
	if _, err := s.db.Exec(ctx, `UPDATE connections SET access_expires_at = NOW() + interval '30 seconds' WHERE id = $1`, list[0].ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if tok, err := p.Token(ctx, "Drive"); err != nil || tok != "at-2" {
			t.Fatalf("refreshed token = %q, %v", tok, err)
		}
	}
	if refreshes != 1 {
		t.Fatalf("refreshed %d times, want 1", refreshes)
	}
	// A reconnect that comes back as the same account says nothing; one
	// that comes back as another account goes through, and says so.
	reconnect := func() string {
		t.Helper()
		rec := doConn(t, s, uid, http.MethodPost, "/api/connections/oauth/start", map[string]any{"provider": "google", "connectionId": list[0].ID})
		var out struct{ URL string }
		json.Unmarshal(rec.Body.Bytes(), &out)
		u, _ := url.Parse(out.URL)
		return callback(uid, "code=the-code&state="+u.Query().Get("state"))
	}
	if loc := reconnect(); loc != "/connections" {
		t.Fatalf("same-account reconnect went to %q", loc)
	}
	idToken = idTokenFor("partner@example.com")
	loc := reconnect()
	lu, _ := url.Parse(loc)
	if lu.Path != "/connections" || !strings.Contains(lu.Query().Get("warning"), "Drive now reaches partner@example.com, not me@example.com") {
		t.Fatalf("account-changing reconnect went to %q", loc)
	}
	if list, _ = s.teamConnections(ctx, teamOf(uid)); list[0].Account != "partner@example.com" {
		t.Fatalf("reconnected account = %q", list[0].Account)
	}

	// The key cannot be replaced by hand on an OAuth connection.
	if rec := doConn(t, s, uid, http.MethodPut, "/api/connections/"+jsonNumber(list[0].ID), map[string]string{"title": "Drive", "secret": "0123456789"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("secret on oauth: want 400, got %d", rec.Code)
	}
}

func TestCheckOAuthEnv(t *testing.T) {
	t.Setenv("DROPBOX_CLIENT_ID", "")
	t.Setenv("DROPBOX_CLIENT_SECRET", "")
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "")
	if err := CheckOAuthEnv(); err != nil {
		t.Fatalf("nothing set: %v", err)
	}
	t.Setenv("DROPBOX_CLIENT_ID", "x")
	if err := CheckOAuthEnv(); err == nil {
		t.Fatal("half a pair was accepted")
	}
}
