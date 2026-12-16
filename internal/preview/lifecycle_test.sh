#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in bind|term) ;; *) echo 'Usage: lifecycle_test.sh bind|term' >&2; exit 2 ;; esac
sandbox=$(mktemp -d)
first=''
second=''
cleanup() {
  for pid in "$second" "$first"; do
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      pkill -TERM -P "$pid" 2>/dev/null || true
      kill -TERM "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  rm -rf -- "$sandbox"
}
trap cleanup EXIT
mkdir "$sandbox/one" "$sandbox/two"
if curl -fsS --max-time 1 http://127.0.0.1:18080/recordings/review >/dev/null 2>&1; then
  echo 'A preview is already running on port 18080' >&2
  exit 2
fi
TMPDIR="$sandbox/one" preview >"$sandbox/one.log" 2>&1 &
first=$!
for ((i=0;i<300;i++)); do
  if curl -fsS --max-time 1 http://127.0.0.1:18080/recordings/review >/dev/null 2>&1; then break; fi
  if ! kill -0 "$first" 2>/dev/null; then echo 'first preview exited before ready' >&2; exit 1; fi
  sleep 0.2
done
if ! curl -fsS --max-time 1 http://127.0.0.1:18080/recordings/review >/dev/null 2>&1; then echo 'first preview did not become ready' >&2; exit 1; fi
first_watcher=$(pgrep -P "$first" -x air || true)
if [ -z "$first_watcher" ]; then echo 'first Air watcher not found' >&2; exit 1; fi
first_session=$(find "$sandbox/one" -mindepth 1 -maxdepth 1 -type d -name 'voice-preview.*' -print)
first_server=$(pgrep -f "^$first_session/app$" || true)
if [ -z "$first_server" ]; then echo 'first server process not found' >&2; exit 1; fi
if [ "$1" = bind ]; then
  TMPDIR="$sandbox/two" preview >"$sandbox/two.log" 2>&1 &
  second=$!
  second_watcher=''
  for ((i=0;i<200;i++)); do
    if ! kill -0 "$second" 2>/dev/null; then break; fi
    if [ -z "$second_watcher" ]; then second_watcher=$(pgrep -P "$second" -x air || true); fi
    sleep 0.2
  done
  if kill -0 "$second" 2>/dev/null; then echo 'TestPreviewBindFailure: second launcher remained alive' >&2; exit 1; fi
  if wait "$second"; then echo 'TestPreviewBindFailure: second launcher exited successfully' >&2; exit 1; fi
  second=''
  if [ -z "$second_watcher" ] || kill -0 "$second_watcher" 2>/dev/null; then echo 'TestPreviewBindFailure: second watcher not observed or remains' >&2; exit 1; fi
  if ! grep -q 'address already in use' "$sandbox/two.log"; then echo 'TestPreviewBindFailure: no bind error' >&2; exit 1; fi
  if [ -n "$(find "$sandbox/two" -mindepth 1 -print -quit)" ]; then echo 'TestPreviewBindFailure: session remains' >&2; exit 1; fi
  kill -0 "$first_server"
  kill -0 "$first_watcher"
  curl -fsS --max-time 2 http://127.0.0.1:18080/recordings/review >/dev/null
  echo 'TestPreviewBindFailure: PASS'
else
  kill -TERM "$first"
  for ((i=0;i<100;i++)); do
    if ! kill -0 "$first" 2>/dev/null; then break; fi
    sleep 0.2
  done
  if kill -0 "$first" 2>/dev/null; then echo 'TestPreviewTerm: launcher remained alive' >&2; exit 1; fi
  wait "$first" || true
  first=''
  if kill -0 "$first_watcher" 2>/dev/null; then echo 'TestPreviewTerm: watcher remains' >&2; exit 1; fi
  if kill -0 "$first_server" 2>/dev/null; then echo 'TestPreviewTerm: server remains' >&2; exit 1; fi
  if curl -fsS --max-time 1 http://127.0.0.1:18080/recordings/review >/dev/null 2>&1; then echo 'TestPreviewTerm: listener remains' >&2; exit 1; fi
  if [ -n "$(find "$sandbox/one" -mindepth 1 -print -quit)" ]; then echo 'TestPreviewTerm: session remains' >&2; exit 1; fi
  echo 'TestPreviewTerm: PASS'
fi
