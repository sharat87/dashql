package server

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// failureEmailLogMax is how much of a failed run's log the failure email
// carries — the end, where the error usually is.
const failureEmailLogMax = 2000

// shouldEmailFailure decides whether a failed run mails the script's team's
// editors.
// Only a failure that nobody watched: trigger schedule or email, never
// manual (whoever ran it by hand is looking at the result). And only the
// first failure of a streak: prevStatus is the status of the script's
// previous finished non-manual run ("" when there is none), and a failure
// that follows another failure stays quiet, so a schedule broken every
// minute mails once, not 1440 times a day. The next failure after an ok run
// mails again.
func shouldEmailFailure(trigger, prevStatus string) bool {
	if trigger != "schedule" && trigger != "email" {
		return false
	}
	return prevStatus != "error"
}

// previousAutomaticStatus is the status of the newest finished non-manual run
// of the script before run beforeRunID, or "" when there is none. It feeds
// shouldEmailFailure's streak rule; manual runs don't count either way.
func (s *Server) previousAutomaticStatus(ctx context.Context, scriptID, beforeRunID int64) (string, error) {
	var status string
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE((
			SELECT status FROM script_runs
			WHERE script_id = $1 AND id < $2 AND trigger <> 'manual' AND finished_at IS NOT NULL
			ORDER BY id DESC LIMIT 1
		), '')
	`, scriptID, beforeRunID).Scan(&status)
	return status, err
}

// failureEmail is the subject and plain-text body of a failed run's mail.
// Links are built from BASE_URL, never a request: the script's page, and the
// edit page with ?fix= which hands this run to the agent on load.
func failureEmail(title string, run *ScriptRun, errText, logText string) (subject, body string) {
	base := baseURL()
	subject = fmt.Sprintf("Script “%s” failed", title)
	var b strings.Builder
	fmt.Fprintf(&b, "Your script “%s” failed.\n\n", title)
	fmt.Fprintf(&b, "Trigger: %s\n", run.Trigger)
	fmt.Fprintf(&b, "Started: %s UTC\n", run.StartedAt.UTC().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "Run:     %d\n\n", run.ID)
	b.WriteString("Error:\n" + errText + "\n\n")
	if logText == "" {
		b.WriteString("Log: (empty)\n\n")
	} else {
		b.WriteString("Log (end):\n" + tailString(logText, failureEmailLogMax) + "\n\n")
	}
	fmt.Fprintf(&b, "Script: %s/scripts/%d\n", base, run.ScriptID)
	fmt.Fprintf(&b, "Send this run to the agent: %s/scripts/%d/edit?fix=%d\n\n", base, run.ScriptID, run.ID)
	b.WriteString("You won't get another email for this script until a run succeeds and a later one fails again.")
	return subject, b.String()
}

// notifyRunFailure mails the team's editors about a failed run (the caller's premise:
// recordScriptRun calls it only for status error) when
// shouldEmailFailure says so. Called by recordScriptRun after the outcome
// has landed, so nothing here can change the run's recorded status: the run
// is over, and a mail that can't be sent is logged loudly and dropped (there
// is no retry — the run's page still shows the failure). The decision is a
// quick query; the send itself happens in its own goroutine so the run's
// bookkeeping (and the agent's synchronous run_script) never waits on Resend.
func (s *Server) notifyRunFailure(ctx context.Context, run *ScriptRun, errText, logText string) {
	if !shouldEmailFailure(run.Trigger, "") {
		return // not a trigger that mails at all; skip the query
	}
	prev, err := s.previousAutomaticStatus(ctx, run.ScriptID, run.ID)
	if err != nil {
		log.Printf("script %d run %d: FAILURE EMAIL NOT SENT: read previous run: %v", run.ScriptID, run.ID, err)
		return
	}
	if !shouldEmailFailure(run.Trigger, prev) {
		return
	}
	title, to, err := s.failureRecipients(ctx, run.ScriptID)
	if err != nil {
		log.Printf("script %d run %d: FAILURE EMAIL NOT SENT: read script's editors: %v", run.ScriptID, run.ID, err)
		return
	}
	subject, body := failureEmail(title, run, errText, logText)
	go func() {
		// Its own context: the run's may already be cancelled (shutdown), and
		// sendEmail's client timeout bounds each call anyway.
		for _, addr := range to {
			ctx, cancel := context.WithTimeout(context.Background(), sendEmailTimeout+5*time.Second)
			if err := sendEmail(ctx, addr, subject, body); err != nil {
				log.Printf("script %d run %d: FAILURE EMAIL NOT SENT to %s: %v", run.ScriptID, run.ID, addr, err)
			}
			cancel()
		}
	}()
}

// failureRecipients is the script's title and the address of every editor
// of its team, who each get the failure mail (one each, not one mail to
// all, so no editor sees the others' addresses). Viewers aren't mailed:
// they can't fix the script.
func (s *Server) failureRecipients(ctx context.Context, scriptID int64) (title string, to []string, err error) {
	rows, err := s.db.Query(ctx, `
		SELECT sc.title, u.email FROM scripts sc
		JOIN team_members m ON m.team_id = sc.team_id AND m.role = 'editor'
		JOIN users u ON u.id = m.user_id
		WHERE sc.id = $1 ORDER BY m.user_id`, scriptID)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var addr string
		if err := rows.Scan(&title, &addr); err != nil {
			return "", nil, err
		}
		to = append(to, addr)
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	if len(to) == 0 {
		return "", nil, fmt.Errorf("script %d has no editors to mail", scriptID)
	}
	return title, to, nil
}
