#!/bin/bash
# run.sh - Easy startup script for synthusers with browserjourney support
set -euo pipefail
cd /mnt/s/workspace/synthusers
export PATH="/home/thoda-budha/bin:${PATH}"
export PATH="/home/thoda-budha/chrome/opt/google/chrome:${PATH}:$PATH"

# Verify Chrome is available
if ! command -v google-chrome >/dev/null 2>&1 && ! command -v chromium-browser >/dev/null 2>&1; then
    echo "Warning: No Chrome/Chromium on PATH - browserjourney will skip gracefully"
fi

# Check for config
if [ ! -f config.yaml ]; then
    echo "Error: config.yaml not found"
    exit 1
fi

echo "Starting synthusersd..."
./cmd/synthusersd/synthusersd -config config.yaml &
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