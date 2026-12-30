#!/usr/bin/env bash
# Runs Codex in an empty workspace with selected configuration and history paths hidden.
# Use a dedicated benchmark sign-in. Give this script to clientbench as --codex-launcher.
#
# CODEX_BIN_DIR  directory of the codex program and the helpers beside it (required)
# CODEX_LOGIN        the signed-in Codex home (default ~/.codex)
# CODEX_BENCH_LOGIN  a dedicated Codex home required with --native-shell
# CODEX_BENCH_DRY_RUN=1 prints the launcher argv without starting Codex
#
# The sign-in directory is mounted read-write so Codex can renew its token. Needs Linux and bwrap.
set -euo pipefail

bin=${CODEX_BIN_DIR:?set CODEX_BIN_DIR to the directory that holds the codex program}
if [[ ${1:-} == --native-shell ]]; then
  shift
  login=${CODEX_BENCH_LOGIN:?set CODEX_BENCH_LOGIN to a dedicated benchmark sign-in directory}
  if [[ "$login" -ef "$HOME/.codex" || "$login" -ef "${CODEX_LOGIN:-$HOME/.codex}" ]]; then
    printf '%s\n' 'The native-shell arm requires a benchmark-only sign-in directory.' >&2
    exit 2
  fi
else
  login=${CODEX_LOGIN:-$HOME/.codex}
fi
home=/codex

hide=()
for name in skills plugins memories rules sessions archived_sessions attachments generated_images shell_snapshots; do
  if [ -d "$login/$name" ]; then hide+=(--tmpfs "$home/$name"); fi
done
for name in config.toml history.jsonl AGENTS.md hooks.json; do
  # The driver also tells Codex to ignore its user configuration and rules.
  if [ -f "$login/$name" ] && [ ! -L "$login/$name" ]; then
    exec {blank}</dev/null
    hide+=(--ro-bind-data "$blank" "$home/$name")
  fi
done

command=(bwrap --unshare-pid \
  --ro-bind /usr /usr --ro-bind /etc /etc \
  --symlink usr/bin /bin --symlink usr/sbin /sbin --symlink usr/lib /lib --symlink usr/lib64 /lib64 \
  --ro-bind-try /run/systemd/resolve /run/systemd/resolve \
  --proc /proc --dev /dev --tmpfs /tmp --tmpfs /home/bench --tmpfs /work \
  --ro-bind "$bin" /opt/codex \
  --bind "$login" "$home" "${hide[@]}" \
  --chdir /work --die-with-parent --clearenv \
  --setenv HOME /home/bench --setenv USER bench --setenv LANG C.UTF-8 \
  --setenv PATH /opt/codex:/usr/bin:/bin --setenv CODEX_HOME "$home" --setenv CODEX_SQLITE_HOME /tmp \
  /opt/codex/codex "$@")

if [[ ${CODEX_BENCH_DRY_RUN:-} == 1 ]]; then
  printf '%q ' "${command[@]}"
  printf '\n'
  exit 0
fi
exec "${command[@]}"
