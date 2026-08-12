#!/bin/bash -eu

SOCKET=daemons
WINDOW="$(basename "$PWD")-dev"
LOG_DIR="$PWD/.logs"
LOG_FILE="$LOG_DIR/dev-server.log"

mkdir -p "$LOG_DIR"
: > "$LOG_FILE"

# Ensure tmux server exists
if ! tmux -L "$SOCKET" has-session 2>/dev/null; then
    tmux -L "$SOCKET" new-session -d
fi

# Kill existing window if it exists
tmux -L "$SOCKET" kill-window -t "$WINDOW" 2>/dev/null || true

# Kill any other stale process still listening on port 7050.
# -sTCP:LISTEN ensures we only match the server, not clients (e.g. Caddy)
# that have established connections to this port.
lsof -tiTCP:7050 -sTCP:LISTEN 2>/dev/null | xargs kill -9 2>/dev/null || true

# Start new window
# Write server output to a stable log file so callers can tail it directly
# instead of reading tmux pane history.
tmux -L "$SOCKET" new-window -n "$WINDOW" -c "$PWD" "bash -lc '
set -aeu
source .env
exec go run -tags dev ./cmd/server > \"$LOG_FILE\" 2>&1
'"

printf 'dev server log: %s\n' "$LOG_FILE"
