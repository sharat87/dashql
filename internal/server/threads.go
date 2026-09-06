package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Threads: the global agent's conversations (see global_agent.go). A user
// has any number; each is titled from its first message and holds one
// transcript in llm_messages (thread_id). The server owns the transcript —
// a chat request carries only the new message (or approval verdicts), and
// the reply streams the turn as it runs.
//
//   GET    /api/agent/threads          → {threads}   (?focusKind=&focusId= filters)
//   POST   /api/agent/threads/chat     → NDJSON stream (see threadChat)
//   GET    /api/agent/threads/{id}     → {thread, messages, pendingQueries, labels}
//   DELETE /api/agent/threads/{id}

const (
	// threadTitleMax bounds the title derived from the first message.
	threadTitleMax = 80
	// threadTurnTimeout bounds one whole turn (all its LLM rounds and tool
	// calls), detached from the client's connection: navigating away mid-turn
	// does not abandon the work, and the transcript is saved when it ends.
	threadTurnTimeout = 10 * time.Minute
)

type agentThread struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	// FocusKind/FocusID name the entity the thread was opened from (an edit
	// page's agent pane): "dashboard", "script", "api" or "database" and
	// its id — 0 while it is a create page whose entity doesn't exist yet.
	// Absent for a thread started on the Agents page.
	FocusKind string    `json:"focusKind,omitempty"`
	FocusID   *int64    `json:"focusId,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// threadFocus is the focus a new thread is opened with.
type threadFocus struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
}

func validFocusKind(kind string) bool {
	switch kind {
	case "dashboard", "script", "api", "database":
		return true
	}
	return false
}

// threadChatRequest is the POST /api/agent/threads/chat payload. Exactly one
// of message and approvals drives the turn: a message starts one (creating
// the thread when threadId is 0), approvals resume a paused one.
type threadChatRequest struct {
	ThreadID  int64           `json:"threadId"`
	Message   string          `json:"message"`
	Approvals []agentApproval `json:"approvals,omitempty"`
	// Focus is the entity a NEW thread is about (ignored with a threadId).
	Focus *threadFocus `json:"focus,omitempty"`
	// ClientTimezone is the browser's IANA zone, for schedules. Never stored.
	ClientTimezone string `json:"clientTimezone,omitempty"`
}

// threadLocks serialises turns per thread: a turn runs detached from its
// request, so a second message on the same thread (a reload, a double send)
// must wait rather than interleave writes to one transcript.
var threadLocks sync.Map

func lockThread(id int64) (unlock func(), ok bool) {
	v, _ := threadLocks.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	if !mu.TryLock() {
		return nil, false
	}
	return mu.Unlock, true
}

const threadColumns = `id, title, focus_kind, focus_id, created_at, updated_at`

func scanThread(row pgx.Row) (*agentThread, error) {
	var th agentThread
	var kind *string
	err := row.Scan(&th.ID, &th.Title, &kind, &th.FocusID, &th.CreatedAt, &th.UpdatedAt)
	if kind != nil {
		th.FocusKind = *kind
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return &th, nil
}

func (s *Server) fetchThread(ctx context.Context, userID, id int64) (*agentThread, error) {
	return scanThread(s.db.QueryRow(ctx,
		`SELECT `+threadColumns+` FROM agent_threads WHERE id = $1 AND user_id = $2`, id, userID))
}

// threadTitle derives a thread's title from its first message: the first
// line, clipped.
func threadTitle(message string) string {
	line := strings.TrimSpace(message)
	if i := strings.IndexAny(line, "\n\r"); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	return clip(line, threadTitleMax)
}

func (s *Server) routeThreads(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/agent/threads":
		if r.Method != http.MethodGet {
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		s.listThreads(w, r)
	case r.URL.Path == "/api/agent/threads/chat":
		s.threadChat(w, r)
	default:
		id, ok := pathID(r.URL.Path, "/api/agent/threads/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			s.getThread(w, r, id)
		case http.MethodDelete:
			s.deleteThread(w, r, id)
		default:
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		}
	}
}

// listThreads handles GET /api/agent/threads — newest activity first. With
// focusKind and focusId, only the threads opened from that entity's page.
func (s *Server) listThreads(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	where := `user_id = $1`
	args := []any{currentUser(r).ID}
	if kind := q.Get("focusKind"); kind != "" {
		id, err := strconv.ParseInt(q.Get("focusId"), 10, 64)
		if !validFocusKind(kind) || err != nil {
			http.Error(w, `{"error":"invalid focus"}`, http.StatusBadRequest)
			return
		}
		where += ` AND focus_kind = $2 AND focus_id = $3`
		args = append(args, kind, id)
	}
	rows, err := s.db.Query(r.Context(),
		`SELECT `+threadColumns+` FROM agent_threads WHERE `+where+` ORDER BY updated_at DESC, id DESC`, args...)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rows.Close()
	threads := []agentThread{}
	for rows.Next() {
		th, err := scanThread(rows)
		if err != nil {
			writeErr(w, err)
			return
		}
		threads = append(threads, *th)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
}

// getThread handles GET /api/agent/threads/{id}: the thread, its transcript,
// whatever is awaiting approval, and a label per tool call.
func (s *Server) getThread(w http.ResponseWriter, r *http.Request, id int64) {
	uid := currentUser(r).ID
	th, err := s.fetchThread(r.Context(), uid, id)
	if err != nil {
		handleQueryErr(w, err)
		return
	}
	messages, err := s.loadChat(r.Context(), "thread_id", id)
	if err != nil {
		writeErr(w, err)
		return
	}
	t := &threadTarget{s: s, userID: uid}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread":         th,
		"messages":       messages,
		"pendingQueries": pendingFor(t, messages),
		"labels":         t.callLabels(r.Context(), messages),
	})
}

// deleteThread handles DELETE /api/agent/threads/{id}. Messages cascade.
func (s *Server) deleteThread(w http.ResponseWriter, r *http.Request, id int64) {
	tag, err := s.db.Exec(r.Context(), `DELETE FROM agent_threads WHERE id = $1 AND user_id = $2`, id, currentUser(r).ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// threadChat handles POST /api/agent/threads/chat. It appends the message
// (or resolves the approvals), runs the turn, and streams what happens as
// newline-delimited JSON — one object per line, flushed as it happens:
//
//	{"type":"thread","thread":{...}}          first, always (the id of a new thread)
//	{"type":"thinking"}                       an LLM call is in flight
//	{"type":"tool","text":"Creating …"}       a tool call is about to run
//	{"type":"done","thread":{...},"messages":[...],"stopped":bool,"awaitingApproval":bool,"pendingQueries":[...],"labels":{...}}
//	{"type":"error","error":"...","messages":[...]}
//
// done and error are terminal and carry the transcript as saved; done also
// carries the thread again, since a create-page thread's focus is set by the
// turn that creates the entity. The turn
// itself runs detached from the request's context (threadTurnTimeout) so a
// closed tab never leaves half a turn unsaved.
func (s *Server) threadChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req threadChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, jsonError(err), http.StatusBadRequest)
		return
	}
	req.Message = strings.TrimSpace(req.Message)
	if req.Message == "" && len(req.Approvals) == 0 {
		http.Error(w, `{"error":"message or approvals required"}`, http.StatusBadRequest)
		return
	}
	if req.Message != "" && len(req.Approvals) > 0 {
		http.Error(w, `{"error":"send a message or approvals, not both"}`, http.StatusBadRequest)
		return
	}
	apiKey := os.Getenv("DEEPINFRA_API_KEY")
	if apiKey == "" {
		http.Error(w, `{"error":"DEEPINFRA_API_KEY is not set"}`, http.StatusInternalServerError)
		return
	}
	uid := currentUser(r).ID
	ctx := r.Context()

	var th *agentThread
	if req.ThreadID > 0 {
		t, err := s.fetchThread(ctx, uid, req.ThreadID)
		if err != nil {
			handleQueryErr(w, err)
			return
		}
		th = t
	} else {
		if req.Message == "" {
			http.Error(w, `{"error":"a new thread starts with a message"}`, http.StatusBadRequest)
			return
		}
		var kind *string
		var focusID *int64
		if req.Focus != nil {
			if !validFocusKind(req.Focus.Kind) || req.Focus.ID < 0 {
				http.Error(w, `{"error":"invalid focus"}`, http.StatusBadRequest)
				return
			}
			kind, focusID = &req.Focus.Kind, &req.Focus.ID
		}
		t, err := scanThread(s.db.QueryRow(ctx,
			`INSERT INTO agent_threads (user_id, title, focus_kind, focus_id) VALUES ($1, $2, $3, $4) RETURNING `+threadColumns,
			uid, threadTitle(req.Message), kind, focusID))
		if err != nil {
			writeErr(w, err)
			return
		}
		th = t
	}

	unlock, ok := lockThread(th.ID)
	if !ok {
		http.Error(w, `{"error":"the previous message is still being handled; try again in a moment"}`, http.StatusConflict)
		return
	}
	defer unlock()

	transcript, err := s.loadChat(ctx, "thread_id", th.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	target := &threadTarget{s: s, userID: uid, clientTZ: strings.TrimSpace(req.ClientTimezone), focusKind: th.FocusKind}
	if th.FocusID != nil {
		target.focusID = *th.FocusID
	}
	if req.Message != "" {
		if pendingFor(target, transcript) != nil {
			http.Error(w, `{"error":"approve or deny the pending calls first"}`, http.StatusBadRequest)
			return
		}
		msg := req.Message
		transcript = append(transcript, ChatMessage{Role: "user", Content: &msg})
	}

	// From here on the response is a stream; errors travel as events.
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	var writeMu sync.Mutex
	emit := func(v any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		bs, err := json.Marshal(v)
		if err != nil {
			log.Printf("thread %d: encoding event: %v", th.ID, err)
			return
		}
		// A closed client makes these writes fail; the turn carries on and
		// is saved regardless, so the failure is not worth more than ignoring.
		w.Write(append(bs, '\n'))
		if flusher != nil {
			flusher.Flush()
		}
	}
	emit(map[string]any{"type": "thread", "thread": th})

	turnCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), threadTurnTimeout)
	defer cancel()
	res, turnErr := s.runAgentTurn(turnCtx, apiKey, target, transcript, req.Approvals, threadMaxRounds, func(kind, text string) {
		emit(map[string]any{"type": kind, "text": text})
	})

	// Save whatever the turn produced — every tool that ran is in it — and
	// bump the thread (its updated_at trigger orders the list).
	if err := s.saveChat(turnCtx, "thread_id", th.ID, res.Transcript); err != nil {
		log.Printf("thread %d: saving transcript: %v", th.ID, err)
		emit(map[string]any{"type": "error", "error": "failed to save the conversation: " + err.Error(), "messages": res.Transcript})
		return
	}
	// A create-page thread adopts the entity the agent created as its focus.
	if th.FocusKind != "" && th.FocusID != nil && *th.FocusID == 0 {
		if id := target.created[th.FocusKind]; id > 0 {
			th.FocusID = &id
		}
	}
	if _, err := s.db.Exec(turnCtx, `UPDATE agent_threads SET title = title, focus_id = $2 WHERE id = $1`, th.ID, th.FocusID); err != nil {
		log.Printf("thread %d: touching thread: %v", th.ID, err)
	}

	if turnErr != nil {
		emit(map[string]any{"type": "error", "error": turnErr.Error(), "messages": res.Transcript, "labels": target.callLabels(turnCtx, res.Transcript)})
		return
	}
	done := map[string]any{
		"type":             "done",
		"thread":           th,
		"messages":         res.Transcript,
		"stopped":          res.Stopped,
		"awaitingApproval": res.AwaitingApproval,
		"labels":           target.callLabels(turnCtx, res.Transcript),
	}
	if res.AwaitingApproval {
		done["pendingQueries"] = pendingFor(target, res.Transcript)
	}
	emit(done)
}
