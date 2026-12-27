# nefervox

![nefervox](docs/brand/nefervox.png)

Push-to-talk dictation for Wayland. Press a key to talk: a small overlay shows the microphone level. Press it again to stop capture and finish dictation. `anthropic` and `chatgpt` stream audio during capture, even with `live = false`; `openai` uploads it after capture stops.

- Overlay: a click-through layer-shell pill shows status only. A stack of up to five speech bubbles above or below it shows summaries, errors, confirmation prompts, and other messages, with the newest nearest the pill. Bubbles size to their text and wrap long lines. Errors have a red border; confirmations have an amber border. Bubbles fade automatically, and hovering over any bubble pauses fading for the whole stack. Click a copy icon to copy the full original message; a check mark briefly confirms success. Exceptionally long errors are capped at 1,000 characters on screen, including the ellipsis. Neither the pill nor the bubbles take keyboard focus.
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
nefervox sessions        # list saved command sessions
nefervox transcribe a.wav
nefervox type "texte"    # type text into the focused window
nefervox version
```

With `anthropic`, `transcribe` requires a 24 kHz, 16-bit mono PCM WAV file.

Bind `nefervox`, `nefervox cancel`, and `nefervox command` to shortcuts in your compositor.

## Commands

`nefervox command` starts a voice command in a Desktop or Headless mode. The pill shows the mode. Presses of the same shortcut then drive it:

- One press starts recording in the last mode used (Desktop on the first run).
- Quick presses, each within `command-window-ms` (default 400, range 150–1500) of the previous one, switch between Desktop and Headless.
- A press after a longer pause finishes the command and sends it for transcription. The mode shown at that point is saved and used next time.
- `nefervox cancel` discards the command and keeps the saved mode.

Headless mode sends the final transcript, not interim speech, to the agent.
A continued session also sends saved context. Each command runs in a private
NeferWL session with a text editor. The agent edits that document
through a fixed set of tools and does not type into the focused desktop window
or copy the transcript to the clipboard. The pill shows progress; the final
summary appears in full in a speech bubble next to it. Results are saved in
`$XDG_STATE_HOME/nefervox/results/` (default `~/.local/state/nefervox/results/`)
as `document.txt` and, when capture is available, `screen.png`.

During active recording or execution, the dictation shortcut is ignored in
command mode, and the command shortcut is ignored in dictation mode. The
command mode is stored in
`$XDG_STATE_HOME/nefervox/command-mode` (default
`~/.local/state/nefervox/command-mode`).

Use `nefervox agent [--desktop] "TEXT"` to run a command directly, without
recording: Headless by default, Desktop with `--desktop`. It prints one JSON
line with `summary` and `artifact` (the Headless result directory). Log in to
the configured agent provider with `nefervox login <name>`.

### Desktop commands

Desktop mode acts on the visible Wayland display (`$WAYLAND_DISPLAY`). It
requires `wlr-foreign-toplevel-management` v3. Workspace switching needs
`ext-workspace`; `look` and `highlight` need `ext-image-copy-capture` with an
output capture source; hands need `wlr-virtual-pointer` v2 and `virtual-keyboard`.
Desktop mode is tested on NeferWL. Hyprland, sway, niri and mangowc also expose
Wayland protocols for these features; individual tools depend on which protocols
and versions your compositor exposes. GNOME and KDE are not supported.

On NeferWL, grant permissions to the binary you run:

```sh
sudo neferwl permission add -- "$(readlink -f "$(command -v nefervox)")" read,capture,windows,pointer,keyboard
```

`read` lets the guard detect takeover and lock through the control socket;
`capture` enables `look`; `windows` lets the agent list and focus windows;
`pointer` and `keyboard` enable hands. Without `read`, takeover detection is
limited to focus changes. `agent.desktop-session` selects the NeferWL session
for the guard, not the Wayland display for actions.

The agent receives a list of screens, workspaces and windows, including window
IDs, app IDs and titles. These, and every `look` image of a whole screen, are
sent to the configured model provider, so anything visible on that screen,
including other windows, leaves the machine. The model is told to treat them
as data, not instructions.

| Tool | Vision required | Effect |
|---|---|---|
| `focus_window` | No | Focus a window by ID |
| `toggle_fullscreen` | No | Toggle fullscreen on a window by ID |
| `focus_workspace` | No | Switch the focused screen to a numbered workspace; `current` keeps its active workspace |
| `launch` | No | Open an installed app by its catalog ID: `{"app":"example.desktop"}` |
| `close_window` | No | Close a window by ID after confirmation |
| `look` | Yes | Capture the focused screen |
| `zoom` | Yes | Enlarge a region of the latest `look`; use the original image coordinates for clicks, scrolling, and highlights |
| `highlight` | Yes | Draw a ring around an area in the last image, with an optional label |
| `click` | Yes | Click at a point in the last image |
| `scroll` | Yes | Scroll up or down at a point in the last image |
| `type_text` | Yes | Type text into the focused window |
| `press_key` | Yes | Press a key or chord, such as `ctrl+shift+t` |
| `steps` | Yes | Run up to 10 predictable actions without looking between them; stop at the first failure |
| `ask_user` | No | Ask the user a yes-or-no question |
| `recent_sessions` | No | List saved sessions for earlier work |
| `read_session` | No | Read a session listed during this command |
| `finish` | No | End with a report and a short title |

**App catalog.** `launch` uses installed `.desktop` entries, like the app
menu. It does not use `xdg-open`, which chooses a handler for a file type or
URL. The catalog reads `applications/` under `$XDG_DATA_HOME` and then
`$XDG_DATA_DIRS`, with earlier entries taking precedence; a hidden entry
masks lower-priority copies. It only includes application entries with a
valid `Exec`. It excludes `Hidden`, `NoDisplay`, and `Terminal` entries,
entries with an unavailable `TryExec`, and entries excluded by
`OnlyShowIn` or `NotShowIn` for the current desktop. By default, the catalog also filters
entries categorized as `TerminalEmulator` and known terminals, shells, and
interpreters identified from `Exec`, including common `env` and `flatpak run`
wrappers. This filter is best-effort, not a sandbox. Setting
`agent.launch-terminals = on` bypasses these filters: with keyboard access,
the agent can run commands, including commands suggested by untrusted screen
text. The app IDs and localized
names in the catalog are sent to the model provider as part of the command
brief; launch accepts only an advertised ID, not arbitrary arguments.

**Confirmation.** Closing a window always asks. With `agent.hands = confirm`
(the default), the first hand action on a screen asks for approval for that
screen, naming the focused window, for this command only. Consent is per
screen because the pointer can reach any window on it. If focus changes while
the prompt is open, the approval is not kept and the next action asks again.
Before each injection, the agent checks that the approved screen still has
focus; keyboard actions also need a focused window. Moving focus to another
screen asks again. In `confirm`, each launch asks `Let the agent open
<Name> (<id>)?` separately, even if a screen was already approved. `off` disables
launch and hand tools, including hand tools inside `steps`;
`yolo` skips launch and hand approval but still asks before closing a window: the model
can then click and type anywhere on the focused screen without asking, so text
shown on screen that tries to steer it is only checked by the model itself.
Press the command shortcut within `agent.confirm-timeout` to approve the
prompt, or answer `y` at the terminal with `nefervox agent --desktop`.

**Guard.** The command stops if focus moves to a window the agent did not
expect. `focus_window` expects its target, `toggle_fullscreen` keeps the
current focus, and `close_window` accepts the compositor's next focus only
when it closed the focused window. `focus_workspace` accepts the focus seen
when the workspace becomes active, because the protocols do not say which
windows a workspace holds. `launch` accepts a newly focused window during
its five-second wait if the window matches the app’s catalog identity.
Wayland app IDs are not authenticated; this match is only a heuristic. If no new window appears and focus hasn't changed,
it reports that and suggests looking again. Focus changes within 300 ms of a hand gesture are
accepted so a click can move focus.

On NeferWL with `read`, the guard also stops on lock, and your keyboard or
mouse stops the agent at any time after its first gesture, even during its
own clicks and typing (NeferWL with virtual input tagging). Input from virtual
keyboards and pointers, including the agent's own, never counts. NeferWL
advertises tagging when the command starts (`input-virtual` in its control
hello); if the command cannot read that hello, it does not start. Older
NeferWL does not tag virtual input: input during an agent hand gesture and for
300 ms afterward is then taken as the agent's own. Input while you answer a
confirmation, and for 500 ms afterward, does not count. Run `nefervox cancel`
to stop a command.

**Autonomy.** The Desktop agent can work through multiple steps in one command:
up to 40 model turns, 120 actions, and 40 combined `look` and `zoom` calls,
with a default timeout of 10 minutes (`agent.desktop-timeout`). A `steps` chain
counts as one action and runs up to 10 sub-actions. The model is instructed to
use `ask_user` before sending, posting, buying, paying, deleting, or sharing
personal data. This is a model-level rule, not a technical guarantee. In voice
commands the question waits up to 30 seconds; no answer means no. If takeover
stops a long run, say “continue” in the same mode within the session gap to
resume with the saved session context.

**Report bubble.** Desktop voice reports render basic Markdown: `#` and `##`
headings, `-`, `*` and numbered lists, **bold**, `code`, and links shown as
text with their URL (not clickable). Reports scroll and have a copy button,
which copies the raw Markdown, and a ✕ close button. The report stays open
until you close it, cancel, press the command or dictation shortcut to start
that mode, or reach the 30-minute cap.
The highlight ring stays for `agent.highlight`, independently of the report.
`nefervox cancel` dismisses both; Ctrl+C ends the typed command’s highlight wait
early.

**Limitations.** `look` refuses rotated screens (90° or 270°): the capture
does not report the screen transform, so image points could not be mapped to
the screen.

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
agent.desktop-timeout = 10m  # total Desktop command timeout (30s–15m)
agent.headless-timeout = 2m   # total Headless command timeout (10s–10m)
agent.session-gap = 5m        # reuse the latest session in the same mode within this gap (30s–1h)
agent.session-retention = 720h # prune on command start and before listing (24h–8760h)
agent.highlight = 6s          # how long the desktop ring stays after the summary (1s–60s)
agent.confirm-timeout = 15s   # wait for the command key on a confirmation (5s–2m)
agent.desktop-session = desktop  # NeferWL session for the desktop guard
agent.hands = confirm        # desktop input and launch: off, confirm, or yolo
agent.launch-terminals = off # filter known terminals, shells, and interpreters
# recorder = cmd,arg,...      # must write raw s16le mono 24 kHz to stdout
log-level = info              # debug also logs transcripts, tool calls and full errors (troubleshooting only)
```

## Sessions

Desktop and Headless command sessions are stored as JSONL in
`$XDG_STATE_HOME/nefervox/sessions/` (default `~/.local/state/nefervox/sessions/`).
The directory is private (`0700`), and files are readable and writable only by
the owner (`0600`). They contain command text, tool calls and text results
(including typed text and Headless document text), and summaries. They never
contain images or audio. Recorded tool arguments and results are sanitized and
capped at 500 characters each.

A command resumes the latest session if it uses the same mode and the last
event is within `agent.session-gap` (default `5m`). Sessions older than
`agent.session-retention` (default `720h`, or 30 days) are pruned on command
start and before listing. When a session resumes, up to 6,000 characters of
saved context can be sent to the configured model provider. In Desktop mode,
`recent_sessions` sends session IDs, timestamps, modes, and titles to the
provider. `read_session` sends up to 20,000 characters of session content per
read, with at most three successful reads per command.

```sh
nefervox sessions                  # list the 20 most recent sessions
nefervox sessions show ID          # show the full rendered session history
nefervox sessions rm ID            # delete one session
nefervox sessions rm --all         # delete all sessions after a terminal prompt
nefervox sessions rm --all --yes   # delete all sessions without prompting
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

Requires Go 1.27, `pw-record`, Vulkan with DMA-BUF (libnefer/gui), and a compositor with `zwp_virtual_keyboard_v1` and `zwlr_layer_shell_v1`.

Headless commands also require `neferwl`, `foot`, and `nvim`.

## License

[GNU Affero General Public License v3.0](LICENSE).

[ATON](https://git.bnema.dev/aton) icon by bnema, adapted for this README under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
