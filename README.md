# nefervox

Push-to-talk dictation for Wayland. Press a key to talk: a small overlay shows the microphone level. Press it again: the audio goes to a speech-to-text provider and the text is typed into the focused window.

- Overlay: a click-through layer-shell pill drawn with NeferGUI; it never takes focus.
- Typing: `zwp_virtual_keyboard_v1` with a keymap built from the transcript, so accents, `'`, `~`, `^` and non-Latin text come out exactly, whatever the keyboard layout or dead keys. Line breaks become spaces.
- If typing fails, the text goes to the clipboard (`wl-copy`).
- Audio: `pw-record`, 16 kHz mono, kept in memory.

## Usage

```sh
nefervox                 # start, or stop and type
nefervox cancel          # discard the running dictation
nefervox transcribe a.wav
nefervox type "texte"    # type text into the focused window
nefervox providers
```

NeferWL binds:

```ini
bind.cmd+v = spawn nefervox
bind.shift+cmd+v = spawn nefervox cancel
```

Logs: `~/.local/state/nefervox/nefervox.log` (never the transcript).

## Providers

| Name | Credentials | Notes |
|---|---|---|
| `chatgpt` (default) | ChatGPT login stored by zut (`/login openai`) in `~/.local/state/zut/auth.json` | ChatGPT's dictation endpoint; private, OpenAI keeps audio 30 days. The token is refreshed and written back. |
| `openai` | `OPENAI_API_KEY` (or `openai.api-key-env`) | `/audio/transcriptions`; any compatible endpoint through `openai.base-url`. |

## Configuration

`~/.config/nefervox/config`, every key optional:

```ini
provider = chatgpt
language = fr                 # empty: auto-detect
output = type                 # or clipboard
max-duration = 5m
timeout = 60s
type-delay = 2ms
overlay.position = bottom     # or top
prompt =                      # vocabulary hint (openai)
openai.model = gpt-4o-transcribe
openai.base-url = https://api.openai.com/v1
openai.api-key-env = OPENAI_API_KEY
# recorder = cmd,arg,...      # must write raw s16le mono 16 kHz to stdout
```

## Architecture

Hexagonal: `internal/core` runs a dictation through the interfaces in `internal/ports`; types live in `internal/domain`; `internal/adapters` implement the ports.

Adding a provider: a package under `internal/adapters/stt/` implementing `ports.Transcriber` (multipart APIs reuse `stt/upload`), plus one entry in `stt.Providers`.

## Development

```sh
make check     # vet + race tests
make mocks     # regenerate port mocks (mockery)
make install   # ~/.local/bin/nefervox
```

Requires Go 1.27, `pw-record`, Vulkan with DMA-BUF (NeferGUI), and a compositor with `zwp_virtual_keyboard_v1` and `zwlr_layer_shell_v1`.
