#!/usr/bin/env bash
set -euo pipefail

# TestPreviewLauncherFailureCleanup: a failed seed removes only its session.
if ! command -v preview >/dev/null; then
  echo 'TestPreviewLauncherFailureCleanup: preview launcher is missing' >&2
  exit 1
fi
sandbox=$(mktemp -d)
trap 'rm -rf -- "$sandbox"' EXIT
mkdir "$sandbox/work" "$sandbox/tmp" "$sandbox/sentinel"
printf sentinel > "$sandbox/sentinel/probe-123.tmp"
cd "$sandbox/work"
if TMPDIR="$sandbox/tmp" LLAMA_SWAP_VOICE_RECORDINGS_DIR="$sandbox/sentinel" preview >/dev/null 2>&1; then
  echo 'TestPreviewLauncherFailureCleanup: preview unexpectedly succeeded' >&2
  exit 1
fi
if [ -n "$(find "$sandbox/tmp" -mindepth 1 -print -quit)" ]; then
  echo 'TestPreviewLauncherFailureCleanup: session remains after failure' >&2
  exit 1
fi
if [ "$(<"$sandbox/sentinel/probe-123.tmp")" != sentinel ]; then
  echo 'TestPreviewLauncherFailureCleanup: sentinel changed' >&2
  exit 1
fi
echo 'TestPreviewLauncherFailureCleanup: PASS'
