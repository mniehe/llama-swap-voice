{
  pkgs,
  go,
}: let
  preview = pkgs.writeShellApplication {
    name = "preview";
    runtimeInputs = [pkgs.coreutils pkgs.air];
    text = ''
      umask 077
      created=$(mktemp -d "''${TMPDIR:-/tmp}/voice-preview.XXXXXXXX")
      trap 'rm -rf -- "$created"' EXIT
      session=$(cd "$created" && pwd -P)
      air_pid=
      stop_air() {
        if [ -n "$air_pid" ]; then
          kill -TERM "$air_pid" 2>/dev/null || true
          wait "$air_pid" 2>/dev/null || true
          air_pid=
        fi
      }
      trap 'stop_air; exit 130' INT
      trap 'stop_air; exit 143' TERM
      project=$(pwd -P)
      case "$session/" in
        "$project/"*) echo 'Preview temporary directory must be outside the project.' >&2; exit 1 ;;
      esac
      export VOICE_PREVIEW_ROOT="$session"
      VOICE_PREVIEW_CAPABILITY=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
      export VOICE_PREVIEW_CAPABILITY
      printf %s "$VOICE_PREVIEW_CAPABILITY" > "$session/capability"
      mkdir "$session/archive"
      go run -tags preview ./cmd/llama-swap-voice seed
      air &
      air_pid=$!
      for ((attempt=0; attempt<600; attempt++)); do
        if [ -f "$session/failed" ]; then
          cat "$session/failed" >&2
          echo >&2
          stop_air
          exit 1
        fi
        if [ -f "$session/ready" ]; then
          break
        fi
        if ! kill -0 "$air_pid" 2>/dev/null; then
          echo 'Air exited before the preview was ready.' >&2
          wait "$air_pid" || true
          exit 1
        fi
        sleep 0.2
      done
      if [ ! -f "$session/ready" ]; then
        echo 'Preview did not become ready within 120 seconds.' >&2
        stop_air
        exit 1
      fi
      wait "$air_pid"
    '';
  };
in {
  default = pkgs.mkShell {
    name = "llama-swap-voice";

    packages = with pkgs; [
      go
      air
      preview
      gopls
      golangci-lint
      pkg-config

      # Test oracles: the tests skip their checks when these are missing.
      opus-tools
      ffmpeg-headless

      gomod2nix
      cocogitto
      alejandra

      # Writes the query code in internal/database from its SQL.
      sqlc
    ];

    buildInputs = [pkgs.libopus];

    CGO_ENABLED = "1";
  };
}
