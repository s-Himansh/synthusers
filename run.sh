#!/bin/bash
# run.sh - Easy startup script for synthusers with browserjourney support
# Usage: ./run.sh [config]   (default: configs/local.yaml, see configs/example.yaml)
set -euo pipefail
cd /mnt/s/workspace/synthusers
# Real Chrome install first: a bare copy of the chrome binary (e.g. ~/bin/google-chrome)
# cannot find its icudtl.dat and fails to start.
export PATH="/home/thoda-budha/chrome/opt/google/chrome:/home/thoda-budha/bin:${PATH}"
CONFIG="${1:-configs/local.yaml}"

# Verify Chrome is available
if ! command -v google-chrome >/dev/null 2>&1 && ! command -v chromium-browser >/dev/null 2>&1; then
    echo "Warning: No Chrome/Chromium on PATH - browserjourney will skip gracefully"
fi

# Check for config
if [ ! -f "$CONFIG" ]; then
    echo "Error: $CONFIG not found (cp configs/example.yaml configs/local.yaml, or pass a config path)"
    exit 1
fi

make build
echo "Starting synthusersd..."
./bin/synthusersd -config "$CONFIG" &
DAEMON_PID=$!

echo "Daemon PID: $DAEMON_PID"
echo "Commands:"
echo "  Stop: kill $DAEMON_PID"
echo "  Dashboard: http://localhost:8080/api/stats"

# Wait for readiness
for i in $(seq 1 30); do
    if curl -s -o /dev/null -w "%{http_code}" http://localhost:8080/api/stats 2>/dev/null | grep -q "200"; then
        echo "Dashboard ready at http://localhost:8080"
        break
    fi
    sleep 1
done

# Keep running
wait $DAEMON_PID 2>/dev/null || echo "Daemon stopped"
