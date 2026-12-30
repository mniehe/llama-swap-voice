# llama-swap-voice

llama-swap-voice adds speech to the
[llama-swap](https://github.com/mostlygeek/llama-swap) you already run.
llama-swap is a proxy that starts and stops local model servers on demand.
This service puts OpenAI's audio API in front of it. Any client that can talk
to OpenAI can then listen and speak through your own machine.

Two Qwen3 models do the work. One turns speech into text (automatic speech
recognition, ASR). The other turns text into speech (TTS) in a voice that it
copies from a short recording you supply. This is voice cloning.

You get:

- one HTTP service with `/v1/audio/speech` and `/v1/audio/transcriptions`;
- an optional Wyoming listener in the same service, so Home Assistant
  connects directly;
- a NixOS module that runs the service, adds both models to llama-swap and
  connects the two;
- replies that stream as MP3, Opus, WAV or PCM, at any speed from 0.25 to 4;
- a choice of two TTS backends: llama.cpp on any hardware, or a Python server
  on an NVIDIA GPU that also keeps the speaker's accent.

## Quick start

You need a NixOS machine with flakes enabled. These steps run the models on
the CPU. [Options](#options) shows how to use a GPU.

1. Put this `flake.nix` beside your `configuration.nix`. If you already have
   a flake, add the input, the module and the settings to it. `voicebox` is
   an example name for the system.

   ```nix
   {
     inputs = {
       nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
       llama-swap-voice.url = "github:mniehe/llama-swap-voice";
     };

     outputs = {
       nixpkgs,
       llama-swap-voice,
       ...
     }: {
       nixosConfigurations.voicebox = nixpkgs.lib.nixosSystem {
         system = "x86_64-linux";
         modules = [
           ./configuration.nix
           llama-swap-voice.nixosModules.default
           {
             services.llama-swap.enable = true;

             services.llama-swap-voice = {
               enable = true;
               defaultVoice = "sample";
               voices.sample.clip = "/srv/voices/sample.wav";
             };
           }
         ];
       };
     };
   }
   ```

2. Download a recording to clone. This one is the sample from Qwen's
   documentation.

   ```sh
   sudo mkdir -p /srv/voices
   sudo curl -L -o /srv/voices/sample.wav \
     https://qianwen-res.oss-cn-beijing.aliyuncs.com/Qwen3-TTS-Repo/clone.wav
   ```

3. Build and activate the system. The first build downloads four model
   files, about 4.8 GB. llama-swap loads both models when it starts.

   ```sh
   sudo nixos-rebuild switch --flake .#voicebox
   ```

4. Ask the service to speak.

   ```sh
   curl -s localhost:8920/v1/audio/speech \
     -H 'Content-Type: application/json' \
     -d '{"input": "The kitchen lights are off.", "response_format": "mp3"}' \
     -o hello.mp3
   ```

   Play `hello.mp3`. You hear the sentence in the sample voice.

5. Send the recording back to be transcribed.

   ```sh
   curl -s localhost:8920/v1/audio/transcriptions -F file=@hello.mp3
   # {"text":"The kitchen lights are off."}
   ```

From here, [use your own voice](#voices), [move the models to a
GPU](#options) or [connect Home Assistant](#connecting-clients).

## How it works

Clients talk only to the service. The service talks only to llama-swap, and
llama-swap runs one server process for each model.

```mermaid
flowchart LR
  ha[Home Assistant] -->|Wyoming, TCP 10300| svc
  hermes[Hermes] -->|HTTP 8920| svc
  other[Other OpenAI clients] -->|HTTP 8920| svc
  svc[llama-swap-voice service] -->|HTTP 8080| swap[llama-swap]
  swap -->|HTTP| asr[ASR model in llama-server]
  swap -->|HTTP, llamacpp backend| ttsl[TTS model in llama-server]
  swap -->|HTTP, qwentts backend| ttsq[TTS model in Qwen TTS server]
  clips[(Clips)] -.->|read| svc
  clips -.->|read under qwentts| ttsq
```

The service has two entrypoints. Clients use OpenAI's audio API on port
8920. Home Assistant speaks its own voice protocol, Wyoming, and connects to
port 10300 when `wyoming.enable` is on. Both entrypoints share one pipeline
and one set of limits. The ports in the diagram are the defaults, and
llama-swap gives each model server its own port. Only one of the two TTS
servers runs: the `tts.backend` option selects it. `llama-server` is the
HTTP server from llama.cpp, and the Qwen TTS server is a Python program.

**A speech request**

1. A client posts text to `/v1/audio/speech` and can name a voice.
2. The service checks the text and the voice. It then waits its turn, because
   it sends one speech request to the TTS model at a time.
3. The service posts the request to llama-swap. Under the `llamacpp` backend
   it attaches the clip of the voice. Under the `qwentts` backend it sends
   only the name of the voice.
4. llama-swap starts the TTS model if it is not running, then passes the
   request on.
5. The model returns audio as it generates it. The service changes the speed
   if you asked for that, encodes the audio and sends it on immediately.
   Playback can start before the sentence is complete.

**A transcription**

1. A client uploads an audio file to `/v1/audio/transcriptions`.
2. The service decodes the upload to 16 kHz mono WAV, the format the ASR
   model expects.
3. The service posts the WAV to llama-swap, which passes it to the ASR model.
4. The service removes the model's language marker from the transcript and
   returns the text.

The service decodes and encodes all audio itself. It runs no external
program such as ffmpeg.

## Voices

A voice is a name plus a clip: a short recording of one speaker. The TTS
model copies the speaker from the clip each time it speaks.

### Declare a voice

Give each voice a name and the path of its clip:

```nix
services.llama-swap-voice = {
  defaultVoice = "narrator";
  voices.narrator = {
    clip = "/srv/voices/narrator.wav";
    transcript = "The exact words spoken in the clip.";
  };
};
```

A request selects a voice by name. A request that names no voice gets
`defaultVoice`.

The clip stays where it is and never enters the Nix store. Four rules
apply:

- Keep clips outside `/home`. Neither the service nor llama-swap can read it.
- A clip is a `.wav` or `.mp3` file of at most 10 MiB.
- Restart the service after you add a voice.
- Use only recordings that you have the right to clone.

[The voices directory](docs/options.md#the-voices-directory) explains
aliases, clips that you add by hand and how to remove a voice.

### Choose a TTS backend

The `tts.backend` option selects the server that speaks.

| | `llamacpp` (default) | `qwentts` |
|---|---|---|
| Server | `llama-server` from llama.cpp | The Qwen TTS server, which runs [faster-qwen3-tts](https://pypi.org/project/faster-qwen3-tts/) |
| How it clones | From a speaker embedding of the clip only | In context, from the clip plus its exact transcript |
| Result | The voice, without its accent | The voice and its accent |
| Hardware | A CPU, or a GPU that `llamaCpp.backend` selects | An NVIDIA GPU on x86_64 Linux |
| A voice needs | A `.wav` or `.mp3` clip | A `.wav` clip that the group `llama-swap-voice` can read, and a `transcript` |
| Extra download | None | The CUDA Python environment, several GB, and the weights, about 4.5 GB |

A speaker embedding is a numeric summary of how a voice sounds. Keep
`llamacpp` on a CPU or a non-NVIDIA GPU, or when the accent does not
matter. Select `qwentts` on an NVIDIA GPU to keep the accent:

```nix
services.llama-swap-voice.tts.backend = "qwentts";
```

Under `qwentts`, three more things apply:

- A voice with a `null` transcript falls back to embedding-only cloning. That
  keeps the voice but loses its accent.
- The Qwen TTS server reads each clip itself, as llama-swap's user. Make each
  clip readable by the service's group, for example mode `0640` and group
  `llama-swap-voice`. An unreadable clip stops the server at startup, and the
  error appears in llama-swap's upstream log.
- Transcripts and style instructions go into the Nix store, which every user
  can read. Do not put secrets in them.

Nix builds the CUDA environment and the weights only for a system that
selects `qwentts`. `nix flake check` builds neither.

### Prepare a clip

Neither TTS server changes a clip, so prepare each clip once. You need
ffmpeg for this step only.

1. Cut about 30 seconds of clean speech. Start and end on a sentence
   boundary.
2. Measure the loudness of the source.

   ```sh
   ffmpeg -hide_banner -nostats -i source.wav \
     -af loudnorm=I=-22:TP=-1.5:LRA=11:print_format=json -f null -
   ```

3. Normalise the clip with the measured values. Copy `input_i`, `input_tp`,
   `input_lra`, `input_thresh` and `target_offset` from the output of step 2
   into shell variables of the same names. The result is mono, 24 kHz,
   16-bit WAV at -22 LUFS with a true peak of -1.5 dBTP.

   ```sh
   ffmpeg -hide_banner -i source.wav \
     -af loudnorm=I=-22:TP=-1.5:LRA=11:measured_I=$input_i:measured_TP=$input_tp:measured_LRA=$input_lra:measured_thresh=$input_thresh:offset=$target_offset:linear=true:print_format=summary \
     -ac 1 -ar 24000 -sample_fmt s16 narrator.wav
   ```

4. Under `qwentts`, write the exact words of the clip into the `transcript`
   of the voice. The server cannot tell a wrong transcript from a right one,
   and a wrong one ruins the voice.

`loudnorm` can change the character of a voice without a warning.
[Check that a clip has one constant gain](docs/options.md#check-that-a-clip-has-one-constant-gain)
shows how to test for that.

## Options

All options are under `services.llama-swap-voice`.
[Module options](docs/options.md) lists every option with its type, default
and effect.

### How the options fit together

Enable the module, declare one voice and name it as `defaultVoice`. The
module then does the rest:

1. It runs the service on `127.0.0.1:8920` as a sandboxed systemd unit.
2. It downloads the ASR model and the TTS model, each pinned by hash.
3. It adds one entry for each model to `services.llama-swap.settings`, beside
   your own models. An entry is llama-swap's description of one model: its
   name and the command that serves it.
4. It puts both entries in a llama-swap group that keeps them loaded. Set
   `llamaSwap.group.sharing = "takeTurns"` when one GPU cannot also hold a
   chat model.
5. It points the service at that llama-swap.

Besides the voices, most people change only a few options. This example
shows them:

```nix
services.llama-swap-voice = {
  enable = true;

  # Run llama.cpp on an NVIDIA GPU. "vulkan" and "rocm" also work.
  llamaCpp.backend = "cuda";

  # Keep the speaker's accent. This needs an NVIDIA GPU.
  tts.backend = "qwentts";

  # Accept clients from the local network. The service asks for no API key.
  host = "0.0.0.0";
  ipAddressAllow = ["192.168.1.0/24"];
};
```

These are the options in the example, and two related ones:

| Option | Default | Effect |
|---|---|---|
| `tts.backend` | `"llamacpp"` | Selects the TTS server: `"llamacpp"` or `"qwentts"`. |
| `llamaCpp.backend` | `"cpu"` | Selects the hardware for llama.cpp: `"cpu"`, `"cuda"`, `"vulkan"` or `"rocm"`. |
| `host` | `"127.0.0.1"` | The address the service listens on. |
| `ipAddressAllow` | `[]` | Addresses, besides loopback, that the service can exchange packets with. |
| `upstreamURL` | your `services.llama-swap` | The base URL of llama-swap. Set it when llama-swap runs on another machine. |
| `llamaSwap.group.sharing` | `"pinned"` | Selects whether the voice models stay loaded or take turns with your other models. |

Two settings stop evaluation most often. `services.llama-swap.enable` must
be on. And `services.llama-swap.settings.apiKeys` must be unset, because the
service cannot send an API key.

## Connecting clients

Any client of OpenAI's audio API works. Give it the base URL
`http://<host>:8920/v1`, the model names `qwen3-asr` and `qwen3-tts`, and the
name of a voice. The service needs no API key and ignores one if a client
sends it.

### Hermes

Hermes, an AI agent with a voice mode, speaks the OpenAI audio API. Put
this in `~/.hermes/config.yaml`:

```yaml
stt:
  provider: openai
  openai:
    base_url: http://localhost:8920/v1
    api_key: not-needed
    model: qwen3-asr
tts:
  provider: openai
  openai:
    base_url: http://localhost:8920/v1
    api_key: not-needed
    model: qwen3-tts
    voice: sample
```

### Home Assistant

Home Assistant speaks the Wyoming protocol. The service serves it on a
second port, so Home Assistant connects to the service directly.

1. Set `wyoming.enable = true`.
2. Set `wyoming.host` to an address of this machine that Home Assistant can
   reach.
3. Add Home Assistant's address or network to `ipAddressAllow`.
4. Open the port in the firewall: set `wyoming.openFirewall = true`, or
   open port 10300 for one interface.
5. In Home Assistant, add the Wyoming Protocol integration with that host
   and port 10300. It finds speech to text and text to speech.
6. In the voice assistant settings, select a voice, or leave it unset for
   `defaultVoice`.

This example is for Home Assistant in Docker on the default bridge network.
The container reaches the host at `172.17.0.1`.

```nix
services.llama-swap-voice = {
  wyoming = {
    enable = true;
    host = "172.17.0.1";
    # Speak a little faster. 1.0 leaves the speech as the model made it.
    speed = 1.1;
  };
  ipAddressAllow = ["172.17.0.0/16"];
};

# Docker creates 172.17.0.1 when it starts, so bind after it.
systemd.services.llama-swap-voice.after = ["docker.service"];

# Open the port on the bridge only.
networking.firewall.interfaces.docker0.allowedTCPPorts = [10300];
```

`ipAddressAllow = ["172.17.0.0/16"]` admits every container on the default
bridge, not only Home Assistant. To admit Home Assistant alone, allow its
container's own address, or put it on a user-defined Docker network and
allow that network.

`wyoming.speed` sets the speed of every reply over Wyoming. The voice keeps
its pitch.

Some details of how Home Assistant uses the service:

- Home Assistant asks for the service's description every 30 seconds and
  replaces its speech service when the description changes. A change to
  `wyoming.streaming` therefore reaches it within about 30 seconds. To pick
  up a new model name at once, reload the Wyoming integration.
- Home Assistant sorts the voices by description or name. The default voice
  is the one marked `(default)`.
- With `wyoming.streaming = "sentences"`, the default, Home Assistant sends
  the reply of a language model as it is written, and the service speaks
  each sentence as soon as it is complete.
- Each sentence takes one speech slot. Eight sentences in progress at once
  fill the slots, and the next one fails with `busy`. Raise
  `request.maxConcurrentTTS` if many satellites speak at the same time.
- `ipAddressAllow` applies to the whole unit. An address that you allow for
  Wyoming can also reach the HTTP port if `host` is an address that it can
  reach. With `host` on its default, `127.0.0.1`, it cannot.

[Wyoming](docs/options.md#wyoming) lists every option and what evaluation
refuses.

## Reference

| Page | Contents |
|---|---|
| [Module options](docs/options.md) | Every option, the Wyoming and recordings options included; what the module refuses and what it adds to llama-swap; when the models unload; concurrency; the sandbox and the GPU; the environment variables |
| [The HTTP API](docs/api.md) | Endpoints, audio formats, errors and status codes, limits and shutdown; the recordings page; the Wyoming listener's events, limits and errors |
| [Recordings](docs/recordings.md) | Keeping transcription recordings: how they are saved, their files and metadata format, reviews and speaker profiles, retention and the size cap, cleanup, upgrades and rollback |
| [The Qwen TTS server](docs/qwen-tts-server.md) | The Python server of the `qwentts` backend: startup and exit, behaviour under llama-swap, the configuration file, endpoints and errors |

The [recording curation glossary](GLOSSARY.md) describes the intended design,
including features not yet available in the service.

## Running without Nix

The service is one Go binary. To build it you need Go 1.27.1 or later, cgo,
a C compiler, pkg-config and libopus.

1. Install the service.

   ```sh
   go install github.com/mniehe/llama-swap-voice/cmd/llama-swap-voice@latest
   ```

2. Add the two models to your llama-swap configuration. Copy
   [the same entries in YAML](docs/options.md#the-same-entries-in-yaml).

3. Put a clip named `sample.wav` in `~/voices` and start the service.

   ```sh
   LLAMA_SWAP_VOICE_VOICES_DIR=~/voices \
   LLAMA_SWAP_VOICE_VOICES_DEFAULT=sample \
   LLAMA_SWAP_VOICE_UPSTREAM_URL=http://127.0.0.1:8080 \
   llama-swap-voice
   ```

[Environment variables](docs/options.md#environment-variables) lists every
setting. Only the flake builds the Qwen TTS server.

## Development

The flake's development shell supplies the toolchain and the test tools.

```sh
nix develop                    # an interactive shell
nix develop -c go test ./...   # the Go tests; no GPU, model or llama-swap needed
nix flake check                # routine Linux pre-push checks (no VM tests)
nix build -L .#checks.x86_64-linux.qwen-tts-server-tests   # the Python tests; no GPU or torch needed
```

For changes to `nix/module.nix`, `nix/llama-swap.nix`, `nix/models.nix`,
`nix/qwen-tts-config.nix`, `nix/tests/**`, or
`python/qwen_tts_server/config.py`, also run the four non-VM module checks
and the three VM tests on KVM-capable x86_64 Linux:

```sh
nix build -L --no-link .#checks.x86_64-linux.module-eval .#checks.x86_64-linux.duration-corpus .#checks.x86_64-linux.module-model-pins .#checks.x86_64-linux.module-qwen-tts-config .#packages.x86_64-linux.module-vm .#packages.x86_64-linux.module-llama-swap-vm .#packages.x86_64-linux.module-wyoming-vm
```

The Go tests decode the service's own output with opus-tools and ffmpeg.
They skip those checks when the tools are missing, so run them inside the
development shell. `AGENTS.md` lists every verification step.

### Recording archive

`internal/recordings/archive` keeps recordings in one private directory. The
service does not use it yet.

```
recordings.sqlite              metadata, through internal/database
audio/<id>.opus                audio of a recording
audio/<id>.witness             a hard link to the same file, for as long as it exists
audio/<id>.<sha256>.tmp        audio that is being written
```

A row of the `pending_audio` table stands for the audio that no recording
refers to. The archive writes the row before it makes the file and clears it
after the file is durably gone, so an interruption loses track of nothing:

```mermaid
flowchart TD
    A[Commit a pending row with the size and digest] --> B[Create the .tmp file, link its .witness, write and sync it]
    B --> C[Link it to its final name, remove the .tmp name, sync the directory]
    C --> D{Transaction: clear the row, insert the recording, ask the admission}
    D -->|committed| E[Recording is live]
    D -->|refused| I[Commit the identity of the file to its pending row]
    D -->|commit failed| S
    E --> F{Transaction: replace the recording by a pending row with the identity of its file}
    F -->|committed| G{Is every name of the audio that file?}
    F -->|commit failed| S
    I --> G
    G -->|yes| H[Delete the names, sync the directory, clear the row]
    G -->|no| K[Every file and the row stay]
    S[Suspended: every file stays] --> R[Recover: reopen the database, verify the live audio, commit the identities that a witness proves]
    R --> G
```

`Create` accepts only an empty or missing directory. `Open` refuses a directory
without a database, one that other users can access, and one in which the audio
of a recording is missing, differs from the stored digest or is not the same
file as its witness. It deletes nothing before these checks pass, and it reads
every audio file to make them.

The error of a change tells its outcome:

| Error | The change | What to do |
|---|---|---|
| none | is committed | |
| `ErrCleanupPending` | is committed, and deleted audio remains | `Recover` retries the cleanup |
| `ErrUncertain` | may be committed; the archive is suspended | `Recover`, then read the recording |
| `ErrSuspended` | is not committed, because an earlier commit failed | `Recover` |
| any other | is not committed | |

#### What recovery deletes

Recovery runs in `Open` and `Recover`. It deletes a file only when the archive
wrote that very file. The same path and the same content do not prove it, because
another program can put a copy there. The proof has two parts:

- **The witness** is a hard link that the archive makes before it writes the first
  byte. Another name that is the same file as the witness is the archive's own.
- **The identity** is the file's inode number with the time of its last write. The
  archive commits it to the pending row before it removes the first name, because
  the names that are left would prove nothing after a crash.

Before each deletion the archive looks at every name of the audio. When one of them
is another file, or whole audio no longer has the recorded digest, all of them stay
and so does the row, which keeps its full size charged. `Recover` returns an error
that names the file. Once somebody has looked at it and moved it away, the next
recovery finishes. These cases need a person:

- **A crash between creating the `.tmp` file and linking its witness** leaves an
  empty `.tmp` file that nothing proves to be the archive's.
- **A crash before the identity is recorded, and then a replaced file**, leaves one
  name of the archive's own file without proof. After the foreign file, move that
  name away too.
- **A backup must keep hard links**, or `Open` refuses the restored archive. Use
  `cp -a`, `tar`, `rsync -aH` or a filesystem snapshot, and close the archive first.
  A restored file has a new inode number. A cleanup that was pending with a recorded
  identity therefore leaves its files alone after the restore. Rolling a snapshot
  back keeps the inode numbers, so such a cleanup finishes. The live recordings are
  not affected in either case.

Other limits of recovery:

- **After a failed commit nothing is deleted** until the database is reopened,
  the live audio is verified and a new commit succeeds. The database can show a
  change that a power loss would still undo, and that commit rules it out.
- **A recording from schema version 1 has no digest.** The database upgrade keeps
  it, but the archive refuses to open with it, because nothing proves which file
  is its audio.
- **An interrupted `Create`** leaves a directory that neither `Create` nor `Open`
  accepts. The archive does not clean it up. Look at what the directory holds
  before you decide what to do with it.

The archive relies on being the only writer of its directory. A lock refuses a
second archive, and private permissions keep other users out. Another program of
the same user can still replace a file between the last check of it and its
deletion.

### Metadata database

`internal/database` stores recording metadata in SQLite for the archive. The
service does not use it yet: recordings and their JSON files work as
[docs/recordings.md](docs/recordings.md) describes.

The schema is the numbered SQL files in `internal/database/migrations`, and
sqlc writes the Go code from them and from `internal/database/queries`. After
a change to either, regenerate the code and commit it:

```sh
nix develop -c sqlc generate
```

Add a new migration for each schema change once a release has used the
database. A database records only the number of its last migration, so an
edited migration does not run again. The module refuses a database when a
table or an index that the current migrations define is missing or has
different SQL. It does not detect any other edit, such as a changed data
statement.

#### Dataset quota

The quota limits the data that the store holds to 1 GiB. It is a limit on the
data and not on the disk. `ListRecordingSizes` and `SumProfileBytes` measure
the data, and `internal/recordings/quota.go` adds it up and applies the limit:

| Counted | Size |
|---|---|
| Audio of each recording | `audio_bytes`, the length of its Opus file |
| Each text in a row of `recordings`, `profiles` or `recording_speakers` | its length in UTF-8 bytes, a NUL included |
| Each integer in those rows | 8 bytes; `keep` takes 1 |
| Audio of each row of `pending_audio` | `audio_bytes`, from `SumPendingAudioBytes` |

Every row counts once, and a text that several rows repeat, such as a profile
id, counts in each. A negative size or a sum that overflows is an error, and
the change is refused.

A row of `pending_audio` reserves the full size of its audio once, from before
the first byte is written until the files are durably gone. The witness is a second
name of the same file, so it adds no audio. It is not a
measurement of the disk: the files may be partly written, or deleted already. A
recording that is being saved moves from its pending row to its own row in one
transaction, so it never counts twice.

Each check runs in the transaction that makes the change, and the caller rolls
that transaction back when the check returns an error:

- **A new recording** is inserted first. When the data then passes the limit,
  the plan names the fewest temporary recordings to delete, oldest first by
  seconds, nanoseconds and id. It never names the new recording or a kept one.
  When deleting every temporary recording would not make enough room, the
  check returns `ErrFull` and names none. The plan itself deletes nothing.
- **An edit** that makes the data larger and past the limit returns `ErrFull`,
  and no recording is deleted for it. An edit that does not make the data
  larger always passes, and so does setting or clearing `keep`.

Leave free disk space beyond the 1 GiB. The quota does not count the 32-byte
digest of each audio file, the identity in a pending row, SQLite's own overhead, its indexes, the free pages it keeps for reuse, or temporary space:
the rollback journal, which can grow as large as the pages a transaction
changes, and files that are still being written.

### Voice preview

Run the local Review and Library pages with synthetic recordings:

```sh
nix develop -c preview
```

The preview needs the Nix development shell and a browser. It listens on
`127.0.0.1:18080` and prints a seed and URLs for Review and Library. Stop any
other service on that port before starting it. To repeat the generated tones
and transcript variety, set `VOICE_PREVIEW_SEED` to the printed integer on the
next run:

```sh
VOICE_PREVIEW_SEED=42 nix develop -c preview
```

The preview generates tones and synthetic transcripts; it does not open the
service's configured recordings or voices. Recording IDs and timestamps are new
on each run.
Air builds the normal service entry point with the `preview` build tag. It
rebuilds the preview when source files change and the browser reloads.
Edits remain in the private temporary archive until the preview exits. Each
new run creates a fresh archive. A normal exit, including Ctrl+C, removes it;
a forced termination or machine failure can leave the temporary directory
behind. Remove such a directory manually after checking its path.

#### Browser smoke test

Use a disposable copy so the source edits below do not change your checkout.
Run these commands from the repository root:

```sh
sandbox=$(mktemp -d)
mkdir "$sandbox/tree" "$sandbox/tmp"
git archive HEAD | tar -x -C "$sandbox/tree"
cd "$sandbox/tree"
nix develop -c env TMPDIR="$sandbox/tmp" preview
```

Keep the preview running while you perform these checks:

1. Open the printed Review URL. Play the recording and seek to another position.
2. Open Library, follow **Older** to the second page, and return to Review.
3. Open the recording, note its URL, and select **Keep**. Reopen the recording and confirm that it says **Kept**.
4. In the browser console, set `window.previewSmoke = 1`. In the disposable copy, add a comment to `internal/openai/server.go`. Confirm that the page reloads, `window.previewSmoke` is now undefined, and the same recording URL still says **Kept**.
5. Repeat the console and reload check after each of these edits in the disposable copy: change the Review heading in `internal/openai/review.templ`, add a comment to `internal/openai/reviewassets/review.css`, and add a comment to `internal/openai/reviewassets/navigation.js`. Check the new heading on Review and the comments in the corresponding Network responses.
6. Press Ctrl+C. Confirm that `find "$sandbox/tmp" -mindepth 1 -print` prints nothing. Start the same command again and confirm that the newest recording has a different ID. Press Ctrl+C and check the temporary directory again.

After the checks, remove the disposable copy with `rm -rf -- "$sandbox"`.

## Licence

The repository is MIT, and so is the Qwen TTS server's own code.

A binary of the service also includes
[shine-mp3](https://github.com/braheezy/shine-mp3), which is LGPL-2.0, and
links [libopus](https://opus-codec.org), which is BSD-3-Clause. The Review page uses [templ](https://github.com/a-h/templ) v0.3.1118 (MIT). It also embeds [htmx](https://htmx.org/) v2.0.8 (Zero-Clause BSD, 0BSD), with its licence in `internal/openai/reviewassets/HTMX-LICENSE`. The vendored `htmx.min.js` comes from `https://unpkg.com/htmx.org@2.0.8/dist/htmx.min.js` and has SHA-256 `22283ef68cb7545914f0a88a1bdedc7256a703d1d580c1d255217d0a50d31313`; it is not loaded by the Review page.

After changing `internal/openai/review.templ`, regenerate and commit its Go output with `nix develop -c go run github.com/a-h/templ/cmd/templ@v0.3.1118 generate`. After a Go module change, regenerate `gomod2nix.toml` with `nix develop -c gomod2nix generate`.

The metadata database, which the service binary does not include yet, adds
these modules:

- **MIT**: [golang-migrate](https://github.com/golang-migrate/migrate),
  go-humanize, go-isatty and go-strftime.
- **BSD-3-Clause**: [modernc.org/sqlite](https://gitlab.com/cznic/sqlite),
  modernc.org/libc, modernc.org/mathutil, modernc.org/memory, google/uuid and
  bigfft.

Some of these modules include code from other projects, under its own
licence:

- **modernc.org/sqlite**: SQLite, which is in the public domain. Its `vec`
  package holds sqlite-vec (MIT); the metadata database does not use it.
- **modernc.org/libc**: musl (MIT, with parts under BSD-2-Clause and other
  permissive licences), code from the Go project (BSD-3-Clause), go-netdb
  (MIT) and nixpkgs (MIT). Its `LICENSE-3RD-PARTY.md` holds their notices,
  and the notices of some musl files stand only in the source.
- **modernc.org/memory**: code from the Go project and from mmap-go, both
  BSD-3-Clause.

Except for the public-domain code, each of these licences asks a binary to
come with its copyright notice and licence text. A release that includes the
metadata database must therefore ship those texts.

The Qwen3 models are Apache-2.0. The Qwen team publishes them, and
[ggml-org](https://huggingface.co/ggml-org) converts them to GGUF. The
weights that the Qwen TTS server loads, Qwen/Qwen3-TTS-12Hz-1.7B-Base at the
pinned revision, are Apache-2.0 by their model card.

<details>
<summary>Licences in the Qwen TTS server's Python environment</summary>

Each resolved package declares these licences in its metadata:

- **NVIDIA proprietary** (`LicenseRef-NVIDIA-Proprietary`; cusparselt says
  "NVIDIA Proprietary Software"): the CUDA runtime libraries nvidia-cublas,
  -cuda-cccl, -cuda-cupti, -cuda-nvrtc, -cuda-runtime, -cudnn-cu13, -cufft,
  -cufile, -cusolver, -cusparse, -cusparselt-cu13, -nccl-cu13, -nvjitlink,
  -nvshmem-cu13 and -nvtx. The cuda-toolkit metapackage declares no licence
  and installs only its metadata.
- **LGPL-2.1-or-later**: soxr.
- **MPL-2.0**: certifi; tqdm is MPL-2.0 AND MIT.
- **Apache-2.0**: qwen-tts-hf, transformers, accelerate, cuda-bindings,
  cuda-pathfinder, flatbuffers, hf-xet, huggingface-hub, msgpack, requests,
  safetensors and tokenizers; packaging is Apache-2.0 OR BSD-2-Clause and
  regex Apache-2.0 AND CNRI-Python.
- **Compound**: torch is Apache-2.0 AND Apache-2.0 WITH LLVM-exception AND
  BSD-2-Clause AND BSD-3-Clause AND BSL-1.0 AND ISC AND MIT AND Zlib; numpy is
  BSD-3-Clause AND 0BSD AND MIT AND Zlib AND CC0-1.0; llvmlite is BSD-2-Clause
  AND Apache-2.0 WITH LLVM-exception.
- **BSD**: starlette, uvicorn, soundfile, sox, torchaudio, numba, scipy,
  scikit-learn, httpx, httpcore, click, cloudpickle, fsspec, idna, jinja2,
  joblib, lazy-loader, markupsafe, mpmath, networkx, pooch, protobuf, psutil,
  pycparser, pygments, decorator, sympy and threadpoolctl.
- **ISC**: librosa and shellingham.
- **MIT**: faster-qwen3-tts, triton, onnxruntime, annotated-doc, anyio,
  charset-normalizer, einops, filelock, h11, markdown-it-py, mdurl, narwhals,
  platformdirs, pyyaml, rich, setuptools, typer and urllib3; cffi is MIT-0.
- **PSF-2.0**: typing-extensions.

pytest, iniconfig and pluggy (MIT) are used by the tests only. The launcher
also puts the SoX program (GPL-2.0-or-later) on the path, and soundfile loads
libsndfile (LGPL-2.0-or-later), both from nixpkgs.

</details>
