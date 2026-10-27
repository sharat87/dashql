package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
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
// What a client shows of a thread is ONE shape, threadState, built in one
// place: the GET answers it, and every state event of the chat stream is
// it again. So a page that reloads mid-turn, a page that watched the turn
// live and a page that opens the thread tomorrow all hold the same thing.
// Nothing about a thread is told to a live client only.
//
//   GET    /api/agent/threads          → {threads}   (?focusKind=&focusId= filters)
//   POST   /api/agent/threads/chat     → NDJSON stream (see threadChat)
//   GET    /api/agent/threads/{id}     → threadState
//   DELETE /api/agent/threads/{id}
//   POST   /api/agent/threads/{id}/stop
//
// A turn runs detached from the request that started it and checkpoints
// the transcript after every round, with the thread marked running in the
// database (running_since). So a reload shows the turn so far and can
// follow it by polling; a stop cancels it; and a restart finds the threads
// it interrupted (RepairThreads) and closes them out.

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
	FocusKind string `json:"focusKind,omitempty"`
	FocusID   *int64 `json:"focusId,omitempty"`
	// Running is true while a turn is in flight (running_since is set).
	Running bool `json:"running"`
	// LastError is how the latest turn ended when it did not end well: the
	// upstream or save failure, a stop, the round limit. Empty after a turn
	// that finished, and cleared when the next one starts — so the line the
	// chat shows above the prompt survives a reload.
	LastError string    `json:"lastError,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
	// StartedBy is the email of the member who started the thread; null
	// once that account is gone. Every member of the team sees the thread.
	StartedBy *string `json:"startedBy"`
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

// runningTurn is a turn in flight in this process: how to stop it, and what
// it is doing right now (the current step's label, part of threadState).
type runningTurn struct {
	cancel   context.CancelFunc
	mu       sync.Mutex
	progress string
}

func (rt *runningTurn) setProgress(label string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.progress = label
}

func (rt *runningTurn) getProgress() string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.progress
}

// runningTurns holds the turns in flight, by thread id. It serialises turns
// per thread (a second message while one runs is refused) and is what a
// stop request cancels. It is in-memory on purpose: a turn belongs to the
// process running it, and the database's running_since marks what a
// restart interrupted.
var runningTurns sync.Map

func startTurn(id int64, cancel context.CancelFunc) (*runningTurn, bool) {
	rt := &runningTurn{cancel: cancel}
	if _, loaded := runningTurns.LoadOrStore(id, rt); loaded {
		return nil, false
	}
	return rt, true
}

func endTurn(id int64) { runningTurns.Delete(id) }

func runningTurnFor(id int64) *runningTurn {
	if v, ok := runningTurns.Load(id); ok {
		return v.(*runningTurn)
	}
	return nil
}

const threadColumns = `id, title, focus_kind, focus_id, running_since IS NOT NULL, last_error, updated_at,
	(SELECT email FROM users WHERE users.id = agent_threads.user_id)`

func scanThread(row pgx.Row) (*agentThread, error) {
	var th agentThread
	var kind *string
	err := row.Scan(&th.ID, &th.Title, &kind, &th.FocusID, &th.Running, &th.LastError, &th.UpdatedAt, &th.StartedBy)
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

func (s *Server) fetchThread(ctx context.Context, teamID, id int64) (*agentThread, error) {
	return scanThread(s.db.QueryRow(ctx,
		`SELECT `+threadColumns+` FROM agent_threads WHERE id = $1 AND team_id = $2`, id, teamID))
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
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.listThreads(w, r)
	case r.URL.Path == "/api/agent/threads/chat":
		s.threadChat(w, r)
	default:
		id, ok := idFromPath(w, r, "/api/agent/threads/")
		if !ok {
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/stop") && r.Method == http.MethodPost:
			s.stopThread(w, r, id)
		case r.Method == http.MethodGet:
			s.getThread(w, r, id)
		case r.Method == http.MethodDelete:
			s.deleteThread(w, r, id)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// listThreads handles GET /api/agent/threads — newest activity first. With
// focusKind and focusId, only the threads opened from that entity's page.
func (s *Server) listThreads(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	where := `team_id = $1`
	args := []any{currentTeam(r)}
	if kind := q.Get("focusKind"); kind != "" {
		id, err := strconv.ParseInt(q.Get("focusId"), 10, 64)
		if !validFocusKind(kind) || err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid focus")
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

// getThread handles GET /api/agent/threads/{id}: the thread, its transcript
// (checkpointed mid-turn when running) and the rest of threadState.
func (s *Server) getThread(w http.ResponseWriter, r *http.Request, id int64) {
	tid := currentTeam(r)
	th, err := s.fetchThread(r.Context(), tid, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	messages, err := s.loadChat(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.threadState(r.Context(), &threadTarget{s: s, teamID: tid}, th, messages))
}

// threadState is everything a client shows of a thread: the row (running,
// and how the last turn ended), the transcript, the consent-gated calls
// awaiting a verdict, a label per tool call, and what a running turn is
// doing right now. All of it is derived here from the saved thread and
// transcript (plus the in-flight turn's current step), for the GET and for
// the chat stream alike — a field added for one is added for both.
func (s *Server) threadState(ctx context.Context, t *threadTarget, th *agentThread, messages []ChatMessage) map[string]any {
	progress := ""
	if th.Running {
		if rt := runningTurnFor(th.ID); rt != nil {
			progress = rt.getProgress()
		}
	}
	// Labels first: they load the titles, which the pending calls' cards
	// name entities by ("Run script “Daily rates”", not "#779").
	labels := t.callLabels(ctx, messages)
	return map[string]any{
		"thread":         th,
		"messages":       messages,
		"senders":        t.s.messageSenders(ctx, messages),
		"pendingQueries": pendingApprovals(t, messages),
		"labels":         labels,
		"progress":       progress,
	}
}

// messageSenders says who sent each message of a transcript: the sender's
// email at the message's index, null for the agent's and the tools'
// messages and for a sender whose account is gone. A thread is the whole
// team's, so the transcript names who said what. A failed lookup is logged
// and leaves every sender null rather than failing the read.
func (s *Server) messageSenders(ctx context.Context, messages []ChatMessage) []*string {
	senders := make([]*string, len(messages))
	ids := []int64{}
	for _, m := range messages {
		if m.UserID != 0 {
			ids = append(ids, m.UserID)
		}
	}
	if len(ids) == 0 {
		return senders
	}
	emails := map[int64]string{}
	rows, err := s.db.Query(ctx, `SELECT id, email FROM users WHERE id = ANY($1)`, ids)
	if err != nil {
		log.Printf("transcript senders: %v", err)
		return senders
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var email string
		if err := rows.Scan(&id, &email); err != nil {
			log.Printf("transcript senders: %v", err)
			return senders
		}
		emails[id] = email
	}
	for i, m := range messages {
		if e, ok := emails[m.UserID]; ok {
			senders[i] = &e
		}
	}
	return senders
}

// stopThread handles POST /api/agent/threads/{id}/stop: cancels the thread's
// running turn, if this process has one. The turn ends after its current
// step, closes out its transcript and clears the running mark; the reply
// only says whether there was anything to stop.
func (s *Server) stopThread(w http.ResponseWriter, r *http.Request, id int64) {
	if _, err := s.fetchThread(r.Context(), currentTeam(r), id); err != nil {
		writeErr(w, err)
		return
	}
	rt := runningTurnFor(id)
	if rt != nil {
		rt.cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stopped": rt != nil})
}

// RepairThreads closes out every thread a previous process left running: a
// restart mid-turn. Unanswered tool calls (other than the consent-gated
// ones, which are the user's to answer) get an "interrupted" result so the
// transcript is valid for the next turn, and the running mark is cleared.
// Called once at boot, before the server takes requests.
func (s *Server) RepairThreads(ctx context.Context) error {
	rows, err := s.db.Query(ctx, `SELECT id FROM agent_threads WHERE running_since IS NOT NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var found []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		found = append(found, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range found {
		transcript, err := s.loadChat(ctx, id)
		if err != nil {
			return err
		}
		repaired := closeOutInterrupted(transcript, "interrupted: the server restarted before this finished")
		if len(repaired) != len(transcript) {
			if err := s.saveChat(ctx, id, repaired); err != nil {
				return err
			}
		}
		if _, err := s.db.Exec(ctx, `UPDATE agent_threads SET running_since = NULL, last_error = $2 WHERE id = $1`,
			id, "The server restarted before this turn finished."); err != nil {
			return err
		}
		log.Printf("thread %d: closed out a turn interrupted by a restart", id)
	}
	return nil
}

// deleteThread handles DELETE /api/agent/threads/{id}. Messages cascade.
func (s *Server) deleteThread(w http.ResponseWriter, r *http.Request, id int64) {
	tag, err := s.db.Exec(r.Context(), `DELETE FROM agent_threads WHERE id = $1 AND team_id = $2`, id, currentTeam(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// threadChat handles POST /api/agent/threads/chat. It appends the message
// (or resolves the approvals), runs the turn, and streams what happens as
// newline-delimited JSON — one object per line, flushed as it happens:
//
//	{"type":"state", ...threadState}          the thread as saved, right now
//	{"type":"progress","progress":"Creating …"}  the step the turn just started
//
// A state event is threadState — exactly what a GET would answer at that
// moment — and is sent whenever what is saved changes: first (the message
// is on record and the thread is running; a new thread gets its id here),
// after every checkpoint, and last, when the turn has ended (running is
// cleared, and thread.lastError says how if it did not end well). There is
// no separate error event: a failed turn is a state like any other. Once
// the stream has begun nothing is reported outside it. The turn itself
// runs detached from the request's context (threadTurnTimeout) so a closed
// tab never leaves half a turn unsaved.
func (s *Server) threadChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req threadChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Message = strings.TrimSpace(req.Message)
	if req.Message == "" && len(req.Approvals) == 0 {
		writeJSONError(w, http.StatusBadRequest, "message or approvals required")
		return
	}
	if req.Message != "" && len(req.Approvals) > 0 {
		writeJSONError(w, http.StatusBadRequest, "send a message or approvals, not both")
		return
	}
	uid, tid := currentUser(r).ID, currentTeam(r)
	ctx := r.Context()
	// A spent budget refuses the message before anything is saved; the loop
	// checks again before every round.
	if err := s.checkAgentBudget(ctx, tid); err != nil {
		if errors.Is(err, errAgentBudget) {
			writeJSONError(w, http.StatusForbidden, err.Error())
			return
		}
		writeErr(w, err)
		return
	}

	var th *agentThread
	if req.ThreadID > 0 {
		t, err := s.fetchThread(ctx, tid, req.ThreadID)
		if err != nil {
			writeErr(w, err)
			return
		}
		th = t
	} else {
		if req.Message == "" {
			writeJSONError(w, http.StatusBadRequest, "a new thread starts with a message")
			return
		}
		var kind *string
		var focusID *int64
		if req.Focus != nil {
			// A database has no create page with an agent: the agent never
			// creates one, so there is nothing for focus id 0 to become.
			if !validFocusKind(req.Focus.Kind) || req.Focus.ID < 0 || (req.Focus.Kind == "database" && req.Focus.ID == 0) {
				writeJSONError(w, http.StatusBadRequest, "invalid focus")
				return
			}
			kind, focusID = &req.Focus.Kind, &req.Focus.ID
		}
		t, err := scanThread(s.db.QueryRow(ctx,
			`INSERT INTO agent_threads (team_id, user_id, title, focus_kind, focus_id) VALUES ($1, $2, $3, $4, $5) RETURNING `+threadColumns,
			tid, uid, threadTitle(req.Message), kind, focusID))
		if err != nil {
			writeErr(w, err)
			return
		}
		th = t
	}

	// The turn runs detached from the request's context (threadTurnTimeout)
	// so a closed tab never leaves half a turn unsaved; a stop cancels it.
	if th.Running {
		writeJSONError(w, http.StatusConflict, "the previous message is still being handled; stop it or wait for it to finish")
		return
	}
	turnCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), threadTurnTimeout)
	defer cancel()
	rt, ok := startTurn(th.ID, cancel)
	if !ok {
		writeJSONError(w, http.StatusConflict, "the previous message is still being handled; stop it or wait for it to finish")
		return
	}
	defer endTurn(th.ID)

	transcript, err := s.loadChat(ctx, th.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	target := &threadTarget{s: s, teamID: tid, userID: uid, threadID: th.ID, clientTZ: strings.TrimSpace(req.ClientTimezone), focusKind: th.FocusKind}
	if th.FocusID != nil {
		target.focusID = *th.FocusID
	}
	if req.Message != "" {
		if pendingApprovals(target, transcript) != nil {
			writeJSONError(w, http.StatusBadRequest, "approve or deny the pending calls first")
			return
		}
		msg := req.Message
		transcript = append(transcript, ChatMessage{Role: "user", Content: &msg, UserID: uid})
	}
	// The message is on record before anything runs, and the thread is
	// marked running for every other client.
	if err := s.saveChat(ctx, th.ID, transcript); err != nil {
		writeErr(w, err)
		return
	}
	// A turn that starts clears the previous one's last_error; the trigger
	// bumps updated_at, which is what orders the list.
	if _, err := s.db.Exec(ctx, `UPDATE agent_threads SET running_since = now(), last_error = '' WHERE id = $1`, th.ID); err != nil {
		writeErr(w, err)
		return
	}
	th.Running, th.LastError = true, ""
	// Whatever happens below, the thread must not stay marked running: a
	// stuck mark refuses every later message until a restart repairs it.
	saveCtx := context.WithoutCancel(ctx)
	finished := false
	defer func() {
		if finished {
			return
		}
		if _, err := s.db.Exec(saveCtx, `UPDATE agent_threads SET running_since = NULL WHERE id = $1`, th.ID); err != nil {
			log.Printf("thread %d: clearing the running mark: %v", th.ID, err)
		}
	}()

	// From here on the response is a stream; a failure is a state in it.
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
	state := func(transcript []ChatMessage) map[string]any {
		st := s.threadState(saveCtx, target, th, transcript)
		st["type"] = "state"
		return st
	}
	emit(state(transcript))

	// Checkpoints and the final save use saveCtx, which outlives a stop:
	// what a cancelled turn produced must still land.
	res, turnErr := runAgentTurn(turnCtx, target, transcript, req.Approvals, func(label string) {
		rt.setProgress(label)
		emit(map[string]any{"type": "progress", "progress": label})
	}, func(transcript []ChatMessage) error {
		if err := s.saveChat(saveCtx, th.ID, transcript); err != nil {
			return err
		}
		emit(state(transcript))
		return nil
	})
	// A turn that didn't run to completion — a stop, the deadline, an
	// upstream or checkpoint failure — may have left the assistant's calls
	// unanswered; close them out so the transcript stays a valid
	// conversation for the next turn.
	interrupted := turnErr == nil && res.Outcome == turnInterrupted
	switch {
	case interrupted:
		res.Transcript = closeOutInterrupted(res.Transcript, "stopped by the user before this finished")
	case turnErr != nil:
		res.Transcript = closeOutInterrupted(res.Transcript, "interrupted: "+turnErr.Error())
	}

	// Save whatever the turn produced — every tool that ran is in it — and
	// record how it ended on the thread, which is where a client reads it.
	saveErr := s.saveChat(saveCtx, th.ID, res.Transcript)
	th.Running = false
	switch {
	case saveErr != nil:
		// The one state a reload cannot reproduce: the transcript sent below
		// is the turn's, not what the database holds.
		log.Printf("thread %d: saving transcript: %v", th.ID, saveErr)
		th.LastError = "failed to save the conversation: " + saveErr.Error()
	case turnErr != nil:
		th.LastError = turnErr.Error()
	case interrupted:
		th.LastError = "Stopped."
	case res.Outcome == turnRoundLimit:
		th.LastError = "The agent stopped after too many steps."
	}
	// A create-page thread adopts the entity the agent created as its focus.
	if th.FocusKind != "" && th.FocusID != nil && *th.FocusID == 0 {
		if id := target.created[th.FocusKind]; id > 0 {
			th.FocusID = &id
		}
	}
	// Clearing the running mark bumps updated_at; the state carries the new one.
	if err := s.db.QueryRow(saveCtx,
		`UPDATE agent_threads SET running_since = NULL, focus_id = $2, last_error = $3 WHERE id = $1 RETURNING updated_at`,
		th.ID, th.FocusID, th.LastError).Scan(&th.UpdatedAt); err != nil {
		log.Printf("thread %d: finishing thread: %v", th.ID, err)
	} else {
		finished = true
	}
	emit(state(res.Transcript))
}
