#!/usr/bin/env bash
# Run one Antigravity turn in a disposable Docker box.
set +x
set -euo pipefail
exec python3 -I "$(dirname -- "$0")/agybox/launch.py" "$@"
