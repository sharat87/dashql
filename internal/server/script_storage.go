package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"dashql/internal/jsrun"
)

// The bridge between a sandboxed script and the DashQL-owned key/value store
// (migrations/030_script_storage.sql). A script reaches it through $storage —
// not db`Title` — so app-internal state never has to live in one of the
// owner's real databases. The provider is bound to a script id: every call is
// for that script's keys, never another's.

// scriptStorageProvider is the database-backed $storage for a saved script's
// runs. Reads and writes hit the table immediately; a failing write throws at
// the moment it is called (the script can catch it or let the run fail).
type scriptStorageProvider struct {
	s        *Server
	scriptID int64
}

// Get reads one key. A missing key and a JSON null both return nil — on the JS
// side there is no distinction, by design ($storage.set({k: null}) clears k).
func (p scriptStorageProvider) Get(ctx context.Context, name string) (any, error) {
	var raw []byte
	err := p.s.db.QueryRow(ctx,
		`SELECT value FROM script_storage WHERE script_id = $1 AND name = $2`,
		p.scriptID, name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("$storage: %w", err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("$storage: decoding stored value: %w", err)
	}
	return v, nil
}

// Set writes every key in one statement. A nil value becomes JSON null, which
// on the next read is indistinguishable from a missing key — so a null is how
// a script clears a key. Keys absent from the map are untouched.
func (p scriptStorageProvider) Set(ctx context.Context, values map[string]any) error {
	if len(values) == 0 {
		return nil
	}
	// One multi-row upsert: passed through a single JSONB object and expanded
	// with jsonb_each so the whole batch commits atomically, and JSON null
	// survives as the value (jsonb_each_text would drop the "null" split).
	b, err := json.Marshal(values)
	if err != nil {
		return fmt.Errorf("$storage: cannot store a value that is not JSON: %w", err)
	}
	_, err = p.s.db.Exec(ctx, `
		INSERT INTO script_storage (script_id, name, value)
		SELECT $1, j.key, j.value FROM jsonb_each($2::jsonb) AS j
		ON CONFLICT (script_id, name) DO UPDATE SET value = EXCLUDED.value`,
		p.scriptID, b)
	if err != nil {
		return fmt.Errorf("$storage: %w", err)
	}
	return nil
}

// memoryStorageProvider is the $storage for runs that have no saved script to
// attach state to — the in-editor test (POST /api/scripts/test) and the
// script agent's verify/edit run of unsaved code. It is a plain in-memory map
// so the sandbox surface matches a real run: set/get work, nothing persists.
// Backing it with a map (not a JS object) keeps jsrun free of storage
// lifecycle and makes the test path exercise the same $storage object.
type memoryStorageProvider struct {
	mu sync.Mutex
	m  map[string]any
}

// newMemoryStorageProvider returns a fresh in-memory store for one unsaved
// run. Each call gets its own map, so a test run starts empty and never
// persists.
func newMemoryStorageProvider() *memoryStorageProvider {
	return &memoryStorageProvider{m: map[string]any{}}
}

func (p *memoryStorageProvider) Get(_ context.Context, name string) (any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.m[name], nil
}

func (p *memoryStorageProvider) Set(_ context.Context, values map[string]any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range values {
		if v == nil {
			delete(p.m, k)
			continue
		}
		p.m[k] = v
	}
	return nil
}

var _ jsrun.StorageProvider = scriptStorageProvider{}
var _ jsrun.StorageProvider = &memoryStorageProvider{}
