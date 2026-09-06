package server

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"dashql/internal/jsrun"
)

// schedulerPoll is how often the scheduler looks for due scripts. Cron
// granularity is one minute, so a script fires at most this long after its
// scheduled minute.
const schedulerPoll = 20 * time.Second

// RunScheduler fires due scripts until ctx is cancelled. It is a plain
// polling loop over the scripts table: every tick it claims rows whose
// next_run_at has passed, advances their next_run_at, and runs each in its own
// goroutine. Claiming happens inside one transaction with SKIP LOCKED so two
// server instances sharing a database never double-fire a script.
//
// A script whose fire time passed while the server was down is picked up on
// the first tick (one catch-up run, not one per missed slot, because the new
// next_run_at is computed from now).
func (s *Server) RunScheduler(ctx context.Context) {
	t := time.NewTicker(schedulerPoll)
	defer t.Stop()
	for {
		s.fireDueScripts(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type dueScript struct {
	id     int64
	userID int64
	code   string
}

func (s *Server) fireDueScripts(ctx context.Context) {
	due, err := s.claimDueScripts(ctx)
	if err != nil {
		log.Printf("scheduler: claim due scripts: %v", err)
		return
	}
	for _, d := range due {
		run, err := s.startScriptRun(ctx, d.id, "schedule")
		if err != nil {
			log.Printf("scheduler: start run for script %d: %v", d.id, err)
			continue
		}
		go s.finishScriptRun(ctx, run, d.code, s.scriptOptions(d.userID, d.id, jsrun.DefaultLimits, &jsrun.Event{Type: "schedule"}))
	}
}

// claimDueScripts atomically takes every enabled script whose next_run_at
// has passed and moves its next_run_at forward. Returns what to run.
func (s *Server) claimDueScripts(ctx context.Context) ([]dueScript, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT id, user_id, code, schedule FROM scripts
		WHERE enabled AND next_run_at IS NOT NULL AND next_run_at <= NOW()
		FOR UPDATE SKIP LOCKED
	`)
	if err != nil {
		return nil, err
	}
	type claimed struct {
		dueScript
		schedule string
	}
	var found []claimed
	for rows.Next() {
		var c claimed
		if err := rows.Scan(&c.id, &c.userID, &c.code, &c.schedule); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	now := time.Now()
	var due []dueScript
	for _, c := range found {
		next, err := nextRun(c.schedule, now)
		if err != nil {
			// A schedule that no longer parses (shouldn't happen: validated on
			// save) is disabled rather than retried every tick forever.
			log.Printf("scheduler: script %d has an invalid schedule %q; disabling: %v", c.id, c.schedule, err)
			if _, err := tx.Exec(ctx, `UPDATE scripts SET enabled = false, next_run_at = NULL WHERE id = $1`, c.id); err != nil {
				return nil, err
			}
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE scripts SET next_run_at = $1 WHERE id = $2`, next, c.id); err != nil {
			return nil, err
		}
		due = append(due, c.dueScript)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return due, nil
}

// startScriptRun inserts the 'running' row for a run so it is visible while
// in flight.
func (s *Server) startScriptRun(ctx context.Context, scriptID int64, trigger string) (*ScriptRun, error) {
	return scanScriptRun(s.db.QueryRow(ctx, `
		INSERT INTO script_runs (script_id, trigger, status)
		VALUES ($1, $2, 'running')
		RETURNING `+scriptRunColumns, scriptID, trigger))
}

// finishScriptRun executes the code and finalizes the run row, then prunes
// the script's old runs. It is called on its own goroutine; it never returns
// an error because there is nobody to return it to — failures are logged.
func (s *Server) finishScriptRun(ctx context.Context, run *ScriptRun, code string, opts jsrun.Options) {
	s.recordScriptRun(run, jsrun.RunScript(ctx, code, opts))
}

// recordScriptRun finalizes the run row with the outcome and prunes old runs.
func (s *Server) recordScriptRun(run *ScriptRun, res jsrun.Result) {
	status, errText := "ok", ""
	if res.Err != nil {
		status, errText = "error", res.Err.Error()
	}
	// Capture what main(event) returned (nil means "returned nothing"), as
	// JSON for the run UI. A value goja can't represent as JSON (a function,
	// a symbol) fails the marshal; the run still lands, just without a result.
	var result []byte
	if res.Value != nil {
		if b, err := json.Marshal(res.Value); err == nil {
			result = b
		}
	}
	// Use a fresh context for the bookkeeping: the run's ctx may be the
	// (now cancelled) server shutdown context, and the outcome must still land.
	dbCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := s.db.Exec(dbCtx, `
		UPDATE script_runs SET status = $1, finished_at = NOW(), log = $2, error = $3, result = $4 WHERE id = $5
	`, status, res.Log, errText, result, run.ID); err != nil {
		log.Printf("script run %d: record outcome: %v", run.ID, err)
		return
	}
	if _, err := s.db.Exec(dbCtx, `
		DELETE FROM script_runs
		WHERE script_id = $1 AND id NOT IN (
			SELECT id FROM script_runs WHERE script_id = $1 ORDER BY id DESC LIMIT $2
		)
	`, run.ScriptID, scriptRunsRetained); err != nil {
		log.Printf("script run %d: prune old runs: %v", run.ID, err)
	}
}

// RepairScriptRuns closes out every run a previous process left in flight: a
// restart (or a kill -9) between the 'running' insert and the outcome UPDATE
// leaves a row that nothing else will ever finalize, and the UI shows it as
// running forever. One process owns every run it starts, so at boot an
// unfinished row is by definition orphaned. Called once at boot, before the
// scheduler starts — after it, a fresh tick's own rows would be caught.
func (s *Server) RepairScriptRuns(ctx context.Context) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE script_runs
		SET status = 'error', finished_at = NOW(),
		    error = 'interrupted: the server restarted before this finished'
		WHERE finished_at IS NULL
	`)
	if err != nil {
		return err
	}
	if n := tag.RowsAffected(); n > 0 {
		log.Printf("scheduler: closed out %d script run(s) interrupted by a restart", n)
	}
	return nil
}
