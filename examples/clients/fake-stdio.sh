#!/bin/sh
# Serve Pneumatube over stdio against the bundled fake MCP upstream, for trying an MCP client
# with invented data only. Register this script as a stdio MCP server in the client.
#
#   PNEUMATUBE_BIN   path to the pneumatube binary   (default: ./pneumatube beside this script)
#   FAKEMCP_BIN      path to the fakemcp binary      (default: ./fakemcp beside this script)
#   PNEUMATUBE_DENO  path to the pinned Deno binary  (default: ./deno beside this script)
#   PNEUMATUBE_LOG   file that receives the server's JSON log (default: discarded)
#
# The fake upstream listens on a free loopback port and stops when the client disconnects.
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
bin=${PNEUMATUBE_BIN:-$here/pneumatube}
fake=${FAKEMCP_BIN:-$here/fakemcp}
deno=${PNEUMATUBE_DENO:-$here/deno}
log=${PNEUMATUBE_LOG:-/dev/null}

# Keep the supplied Deno path and let the generated file choose the upstream.
without_server_settings='
import os
import sys

deno, program, *args = sys.argv[1:]
env = {name: value for name, value in os.environ.items() if not name.startswith("PNEUMATUBE_")}
if deno:
    env["PNEUMATUBE_DENO"] = deno
os.execvpe(program, [program, *args], env)
'

work=$(mktemp -d)
fake_pid=""
cleanup() {
	[ -n "$fake_pid" ] && kill "$fake_pid" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT INT TERM

# Let the kernel pick a free port, then hand it to the fake upstream.
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
python3 -c "$without_server_settings" "" "$fake" -addr "127.0.0.1:$port" -proxmox-inventory >>"$log" 2>&1 &
fake_pid=$!

tries=0
until python3 -c "import socket,sys; socket.create_connection(('127.0.0.1', $port), 0.2)" 2>/dev/null; do
	tries=$((tries + 1))
	if [ "$tries" -gt 50 ]; then
		echo "fake-stdio: the fake upstream did not start on port $port" >&2
		exit 1
	fi
	sleep 0.1
done

printf 'upstream:\n  name: demo\n  url: http://127.0.0.1:%s/mcp\n' "$port" >"$work/fake.yaml"
python3 -c "$without_server_settings" "$deno" "$bin" serve --stdio --config "$work/fake.yaml" --log-format json 2>>"$log"
