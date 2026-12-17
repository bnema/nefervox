# nefervox

Push-to-talk dictation for Wayland. Press a key to talk: a small overlay shows the microphone level. Press it again to stop capture and finish dictation. `anthropic` and `chatgpt` stream audio during capture, even with `live = false`; `openai` uploads it after capture stops.

- Overlay: a click-through layer-shell pill drawn with NeferGUI, and a speech bubble next to it for an agent's full summary; neither takes focus.
- Typing: `zwp_virtual_keyboard_v1` with a keymap built from the transcript, so accents, `'`, `~`, `^` and non-Latin text come out exactly, whatever the keyboard layout or dead keys. Line breaks become spaces.
- If typing fails, the text goes to the clipboard (`wl-copy`).
- Audio: `pw-record`, 24 kHz mono, kept in memory.

## Usage

```sh
nefervox                 # start, or stop and type
nefervox command         # start a command, or press again (see Commands)
nefervox agent "TEXT"    # run a typed command in the headless editor
nefervox agent --desktop "TEXT"  # run a typed command on the desktop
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
or copy the transcript to the clipboard. The pill shows progress; the final
summary appears in full in a speech bubble next to it. Results are saved in
`$XDG_STATE_HOME/nefervox/results/` (default `~/.local/state/nefervox/results/`)
as `document.txt` and, when capture is available, `screen.png`.

A dictation shortcut pressed during a command, or the command shortcut during a
dictation, is ignored. The mode is stored in
`$XDG_STATE_HOME/nefervox/command-mode` (default
`~/.local/state/nefervox/command-mode`).

Use `nefervox agent [--desktop] "TEXT"` to run a command directly, without
recording: Headless by default, Desktop with `--desktop`. It prints one JSON
line with `summary` and `artifact` (the Headless result directory). Log in to
the configured agent provider with `nefervox login <name>`.

### Desktop commands

Desktop mode acts on your visible NeferWL desktop (NeferWL v0.20.0 or later)
through its control socket. It moves and focuses windows and points at things;
it never clicks, types or moves the pointer.

Setup:

1. Set `control.desktop = on` in the NeferWL config and restart NeferWL.
2. Allow nefervox in `/etc/neferwl/control-allow`, with the absolute path of
   the binary you run (`command -v nefervox`; `make install` puts it in
   `~/.local/bin`):

   ```text
   /home/<user>/.local/bin/nefervox read,act
   ```

3. Optional, for `look`: add the same path to
   `/etc/neferwl/capture-allow` (the file replaces NeferWL's built-in list, so
   keep the entries you need). Without it, commands work from the window list
   only.

Without the socket or the `read,act` rights, a Desktop command stops before
any model call and says what is missing.

The agent receives a text list of outputs, shown workspaces and windows (id,
app ID, output, workspace, visible, focused, floating, fullscreen), never
window titles. Its tools:

| Tool | Effect |
|---|---|
| `move_window` | Move a window to workspace 1–99 or `current` (the focused one) |
| `focus_window`, `focus_workspace` | Focus a window or a workspace |
| `toggle_fullscreen`, `toggle_floating` | Toggle a window state |
| `highlight` | Draw an amber click-through ring around a window, or around an area of its last `look` image; an optional label shows in a callout outside the ring, pointing at it |
| `look` | Capture one window alone and send the image to the model |
| `close_window` | Close a window, after you confirm |
| `finish` | End with a one-sentence summary |

The ring stays for `agent.highlight` after the summary, and the summary stays
as long. `nefervox agent --desktop` prints its JSON result, then waits while a
ring is shown; Ctrl+C ends the wait early.

`look` and `highlight` need nefervox to run on the Wayland display of
`agent.desktop-session`. When nefervox cannot confirm that (another display,
or the session's `meta.json` is missing, unreadable or invalid), the agent
gets no `look` and is told that highlight is unavailable; the command goes on
without them.

**Confirmation.** Before `close_window`, the pill shows "Close <app>?" with an
amber dot. One press of the command shortcut within `agent.confirm-timeout`
confirms; presses in the first 200 ms are ignored, so a stray press cannot
confirm a prompt you have not read. A timeout declines, and the agent is told
"not confirmed". After one decline, the command closes nothing else.
`nefervox cancel` stops the whole command. `nefervox agent --desktop` asks on
the terminal (`y` confirms) and declines when there is no terminal.

**Guard.** The command stops at once, with no further gesture, and clears the
ring when:

- you use the keyboard, mouse or touchpad after its first gesture (takeover);
- the desktop locks;
- the focus moves to a window the agent did not focus;
- a target window no longer exists;
- the NeferWL session ends;
- you run `nefervox cancel` (bind it to a key to stop any command).

**Limits.** A Desktop command uses at most 6 model turns, 16 actions and 3
`look` images, within `agent.timeout`.

**Security.** Any process of your user can run `nefervox agent --desktop` and,
through it, use the `read,act` rights granted to nefervox: listing nefervox
extends those rights to every same-user program. Listing nefervox in
`/etc/neferwl/capture-allow` also lets the agent read window contents through
`look`, and so extends window reading to every same-user program as well.
`nefervox agent --desktop` offers `look` only when both stdin and stdout are
terminals, which keeps window images out of scripts and pipes; from those it
works from the window list only. This check is not a security boundary: a
same-user program can open a pseudo-terminal and pass it. Voice commands are
not affected.

### Latency

A control round trip takes about 0.02 ms and a 1280×800 screenshot about 24 ms
in the reference measurements; Headless sessions here are 1024×640. Model
turns typically dominate at 1–5 s. The session opens before the first model
turn, and each validated tool call runs as soon as it is complete. The
planner asks the model to check the document text first and use a screenshot
only when needed. Document contents returned by `read_document` and screenshots
requested through `look` are sent to the configured model provider.

The command log in `~/.local/state/nefervox/nefervox.log` records
one `agent command` line per command with `mode`, `turns`, `actions`, `shots`,
`open_ms`, `first_action_ms`, `total_ms`, and `err` (the error type). At the
default `info` level, log lines carry counters and error types, never
transcripts, window titles or error text; the one exception is the provider's
token-refresh warning, which names the HTTP failure. `log-level = debug` adds
transcripts, tool arguments and results (window images by size only), the
model's text and summary, full error text (`err_text`) and the highlight
mapping, for troubleshooting only. The file is created with mode 0600.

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
agent.highlight = 6s          # how long the desktop ring stays after the summary (1s–60s)
agent.confirm-timeout = 15s   # wait for the command key on a confirmation (5s–2m)
agent.desktop-session = desktop  # NeferWL session that Desktop commands control
# recorder = cmd,arg,...      # must write raw s16le mono 24 kHz to stdout
log-level = info              # debug also logs transcripts, tool calls and full errors (troubleshooting only)
```

## Architecture

Hexagonal: `internal/core` runs dictation, headless and desktop commands through the interfaces in `internal/ports`; types live in `internal/domain`; `internal/adapters` implement the ports.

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
