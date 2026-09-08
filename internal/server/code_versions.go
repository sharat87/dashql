package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Code history (migration 037): the code of a dashboard, a script or an API
// (its SQL) at every save that changed it. Every path that writes an entity
// calls recordCodeVersion after the row write — the forms and the agent
// share those paths, so the history is complete by construction.

// codeVersionsRetained is how many versions to keep per entity.
const codeVersionsRetained = 20

// codeVersionDB is what recordCodeVersion needs: the pool, or the
// transaction the save is running in.
type codeVersionDB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// codeVersionColumn maps an entity kind to its owner column.
func codeVersionColumn(kind string) (string, error) {
	switch kind {
	case "dashboard":
		return "dashboard_id", nil
	case "script":
		return "script_id", nil
	case "api":
		return "api_id", nil
	}
	return "", fmt.Errorf("no code history for kind %q", kind)
}

// recordCodeVersion appends a version when the code differs from the latest
// recorded one (so a save that only changed the title records nothing), then
// prunes the entity's history.
func recordCodeVersion(ctx context.Context, db codeVersionDB, kind string, entityID int64, code string) error {
	col, err := codeVersionColumn(kind)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `
		INSERT INTO code_versions (`+col+`, code)
		SELECT $1, $2 WHERE $2 IS DISTINCT FROM
		(SELECT code FROM code_versions WHERE `+col+` = $1 ORDER BY id DESC LIMIT 1)`, entityID, code)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `
		DELETE FROM code_versions WHERE `+col+` = $1 AND id NOT IN
		(SELECT id FROM code_versions WHERE `+col+` = $1 ORDER BY id DESC LIMIT $2)`, entityID, codeVersionsRetained)
	return err
}

// CodeVersion is one entry of an entity's history. Code is filled only when
// one version is fetched.
type CodeVersion struct {
	ID      int64     `json:"id"`
	SavedAt time.Time `json:"savedAt"`
	Chars   int       `json:"chars"`
	Lines   int       `json:"lines"`
	Code    string    `json:"code,omitempty"`
}

// listCodeVersions reads an entity's history, newest first. Ownership is the
// caller's to check (it fetches the entity first).
func (s *Server) listCodeVersions(ctx context.Context, kind string, entityID int64) ([]CodeVersion, error) {
	col, err := codeVersionColumn(kind)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT id, saved_at, length(code), 1 + length(code) - length(replace(code, E'\n', ''))
		FROM code_versions WHERE `+col+` = $1 ORDER BY id DESC`, entityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CodeVersion{}
	for rows.Next() {
		var v CodeVersion
		if err := rows.Scan(&v.ID, &v.SavedAt, &v.Chars, &v.Lines); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// fetchCodeVersion reads one version of an entity's history, with its code.
func (s *Server) fetchCodeVersion(ctx context.Context, kind string, entityID, versionID int64) (*CodeVersion, error) {
	col, err := codeVersionColumn(kind)
	if err != nil {
		return nil, err
	}
	var v CodeVersion
	err = s.db.QueryRow(ctx, `
		SELECT id, saved_at, length(code), 1 + length(code) - length(replace(code, E'\n', '')), code
		FROM code_versions WHERE `+col+` = $1 AND id = $2`, entityID, versionID).Scan(&v.ID, &v.SavedAt, &v.Chars, &v.Lines, &v.Code)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}
