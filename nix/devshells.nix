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
      trap 'exit 130' INT
      trap 'exit 143' TERM
      project=$(pwd -P)
      case "$session/" in
        "$project/"*) echo 'Preview temporary directory must be outside the project.' >&2; exit 1 ;;
      esac
      export VOICE_PREVIEW_ROOT="$session"
      VOICE_PREVIEW_CAPABILITY=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
      export VOICE_PREVIEW_CAPABILITY
      printf %s "$VOICE_PREVIEW_CAPABILITY" > "$session/capability"
      mkdir "$session/archive"
      go run ./cmd/voice-preview seed
      air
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
    ];

    buildInputs = [pkgs.libopus];

    CGO_ENABLED = "1";
  };
}
