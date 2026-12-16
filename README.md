# nefervox

Push-to-talk dictation for Wayland. Press a key to talk: a small overlay shows the microphone level. Press it again to stop capture and finish dictation. `anthropic` and `chatgpt` stream audio during capture, even with `live = false`; `openai` uploads it after capture stops.

- Overlay: a click-through layer-shell pill drawn with NeferGUI; it never takes focus.
- Typing: `zwp_virtual_keyboard_v1` with a keymap built from the transcript, so accents, `'`, `~`, `^` and non-Latin text come out exactly, whatever the keyboard layout or dead keys. Line breaks become spaces.
- If typing fails, the text goes to the clipboard (`wl-copy`).
- Audio: `pw-record`, 24 kHz mono, kept in memory.

## Usage

```sh
nefervox                 # start, or stop and type
nefervox command         # start a command, or press again (see Commands)
nefervox agent "TEXT"    # run a typed command in the headless editor
nefervox cancel          # discard the running dictation or command
nefervox login [P]       # log in to provider P (default: the configured one)
nefervox logout P
nefervox providers       # providers and login state (* = configured)
nefervox transcribe a.wav
nefervox type "texte"    # type text into the focused window
nefervox version
```

With `anthropic`, `transcribe` requires a 24 kHz, 16-bit mono PCM WAV file.

NeferWL binds:

```ini
bind.cmd+v = spawn nefervox
bind.shift+cmd+v = spawn nefervox cancel
bind.cmd+shift+space = spawn nefervox command
```

## Commands

`nefervox command` starts a voice command in a Desktop or Headless mode. The pill shows the mode. Presses of the same shortcut then drive it:

- One press starts recording in the last mode used (Desktop on the first run).
- Quick presses, each within `command-window-ms` (default 400, range 150–1500) of the previous one, switch between Desktop and Headless.
- A press after a longer pause finishes the command and sends it for transcription. The mode shown at that point is saved and used next time.
- `nefervox cancel` discards the command and keeps the saved mode.

Headless mode sends only the final transcript to the agent. Each command runs
in a private NeferWL session with a text editor. The agent edits that document
through a fixed set of tools and does not type into the focused desktop window
or copy the transcript to the clipboard. The pill shows progress and the final
summary. Results are saved in `$XDG_STATE_HOME/nefervox/results/` (default
`~/.local/state/nefervox/results/`) as `document.txt` and, when capture is
available, `screen.png`.

Desktop commands are not available yet. A dictation shortcut pressed during a
command, or the command shortcut during a dictation, is ignored. The mode is
stored in `$XDG_STATE_HOME/nefervox/command-mode` (default
`~/.local/state/nefervox/command-mode`).

Use `nefervox agent "TEXT"` to run a Headless command directly, without
recording. It prints one JSON line with `summary` and `artifact` (the result
directory). Log in to the configured agent provider with `nefervox login <name>`.

### Latency

A control round trip takes about 0.02 ms and a 1280×800 screenshot about 24 ms
in the reference measurements; Headless sessions here are 1024×640. Model
turns typically dominate at 1–5 s. The session starts while the first turn
streams, and each validated tool call runs as soon as it is complete. The
planner asks the model to check the document text first and use a screenshot
only when needed. Document contents returned by `read_document` and screenshots
requested through `look` are sent to the configured model provider.

The command log in `~/.local/state/nefervox/nefervox.log` records `turns`,
`actions`, `shots`, `open_ms`, `first_action_ms`, `total_ms`, and `err`, not the
transcript.

## Providers

| Name | `nefervox login` | Notes |
|---|---|---|
| `chatgpt` (default) | ChatGPT account in the browser (Codex OAuth, callback on `localhost:1455`) | Streams via OpenAI's Realtime API, with block fallback to ChatGPT's private dictation endpoint. OpenAI keeps audio sent to the dictation endpoint for 30 days. |
| `anthropic` | Claude Pro/Max account in the browser (callback on `localhost:53692`) | Claude Code's private dictation endpoint; requires a Pro/Max plan. |
| `openai` | API key, typed without echo | `/audio/transcriptions`; any compatible endpoint through `openai.base-url`. |

Browser providers require `nefervox login <name>` once. OpenAI also accepts `$OPENAI_API_KEY` (name set by `openai.api-key-env`), which takes precedence over the stored key.

Logins live in `~/.local/state/nefervox/auth.json` (mode 0600). Expired OAuth tokens are refreshed and saved before use.

For `anthropic` and `chatgpt`, set `live = true` and `output = type` to show text
as you speak (corrections only backspace over text nefervox typed). Live text
uses `type-delay` between keys; `typing`
and `typing.max-duration` apply only to text typed at the end. A window/focus
change stops typing and sends the final text to the clipboard. Cancel erases
live text best-effort, except after a focus change or typing failure, or on
SIGINT/SIGTERM. Cancel does not retract audio already sent.
Live text needs the compositor's `wlr-foreign-toplevel-management` protocol to
see focus changes; without it, text is typed once at the end.

## Configuration

`~/.config/nefervox/config`, every key optional:

```ini
provider = chatgpt
language = fr                 # empty: auto-detect
output = type                 # or clipboard
live = true   # anthropic, chatgpt: type while you speak, corrected as it goes; false types once at the end
max-duration = 5m
timeout = 60s                 # stream final wait after stop; block/fallback and transcribe FILE.wav get max(timeout, half audio duration + 40s)
typing = natural              # phrases flow, random pauses only after , ; : . ! ? …; or instant
typing.max-duration = 1.5s    # natural typing never takes longer (unless type-delay forces it)
type-delay = 2ms              # pause between keys; the shortest one when natural
trailing-space = true         # space after each dictation, so two in a row don't stick
overlay.position = bottom     # or top
prompt =                      # vocabulary hint (openai)
openai.model = gpt-4o-transcribe
openai.base-url = https://api.openai.com/v1
openai.api-key-env = OPENAI_API_KEY
# agent.provider = chatgpt   # follows provider for chatgpt/anthropic; otherwise chatgpt
# agent.model = gpt-5.5      # defaults to gpt-5.5 or claude-sonnet-5-5 by provider
agent.timeout = 2m            # total agent timeout (10s–10m)
# recorder = cmd,arg,...      # must write raw s16le mono 24 kHz to stdout
```

## Architecture

Hexagonal: `internal/core` runs dictation and headless commands through the interfaces in `internal/ports`; types live in `internal/domain`; `internal/adapters` implement the ports.

Adding a provider: a package under `internal/adapters/stt/` implementing `ports.Transcriber` (multipart APIs reuse `stt/upload`), plus one `stt.Providers` entry giving its transcriber and its `ports.Authenticator` (`credentials/apikey` covers API keys). The ChatGPT and Claude subscription logins and transcribers come from [`bnema.dev/libnefer/ai`](https://bnema.dev/libnefer/ai), adapted to the ports by `internal/adapters/aibridge`.

## Development

```sh
make check        # build, vet, tests and lint
make race         # race detector
make e2e          # isolated headless integration tests
make mocks        # regenerate port mocks (mockery)
make install      # ~/.local/bin/nefervox
make go-install   # $GOBIN, or $GOPATH/bin
```

Requires Go 1.27, `pw-record`, Vulkan with DMA-BUF (NeferGUI), and a compositor with `zwp_virtual_keyboard_v1` and `zwlr_layer_shell_v1`.

Headless commands also require `neferwl`, `foot`, and `nvim`.

## License

[GNU Affero General Public License v3.0](LICENSE).
