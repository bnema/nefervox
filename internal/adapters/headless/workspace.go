// Package headless opens isolated NeferWL editor workspaces.
package headless

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/session"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

const editorMark = "nvx-doc"

type Options struct {
	// OnSession observes a ready session; ownership remains with the workspace.
	OnSession            func(*session.Session)
	ResultDirErr         error // Reported by Keep if the result path could not be resolved.
	Bin, ResultDir, Size string
	TTL                  time.Duration
}

type Workspaces struct{ Opts Options }

func (w *Workspaces) Check() error {
	bin := w.Opts.Bin
	if bin == "" {
		var err error
		bin, err = session.ResolveBin()
		if err != nil {
			return fmt.Errorf("%w: neferwl: %w", domain.ErrCapabilityMissing, err)
		}
	}
	if _, err := exec.LookPath(bin); err != nil {
		return fmt.Errorf("%w: neferwl: %w", domain.ErrCapabilityMissing, err)
	}
	for _, name := range []string{"foot", "nvim"} {
		if _, err := exec.LookPath(name); err != nil {
			return fmt.Errorf("%w: %s: %w", domain.ErrCapabilityMissing, name, err)
		}
	}
	return nil
}

func (w *Workspaces) Open(ctx context.Context, vision bool) (_ ports.Workspace, err error) {
	size := w.Opts.Size
	if size == "" {
		size = "1024x640"
	}
	s, err := session.Start(ctx, session.Options{Bin: w.Opts.Bin, Size: size, TTL: w.Opts.TTL})
	if err != nil {
		return nil, err
	}
	var c *control.Client
	var fifo *os.File
	defer func() {
		if err != nil {
			if c != nil {
				err = errors.Join(err, c.Close())
			}
			if fifo != nil {
				err = errors.Join(err, fifo.Close())
			}
			err = errors.Join(err, s.Close())
		}
	}()
	dialCtx, cancelDial := context.WithTimeout(ctx, requestTimeout)
	c, err = s.Dial(dialCtx)
	cancelDial()
	if err != nil {
		return nil, fmt.Errorf("headless: dial session: %w", mapErr(err))
	}
	hello := c.Hello()
	if err := checkCaps(hello, vision); err != nil {
		return nil, err
	}
	if err := validPath(s.Root); err != nil {
		return nil, err
	}
	fifoPath := filepath.Join(s.Root, "events.fifo")
	rc := filepath.Join(s.Root, "nvx.vim")
	doc := filepath.Join(s.Root, "document.txt")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		return nil, err
	}
	fifo, err = os.OpenFile(fifoPath, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(rc, []byte(editorRC(fifoPath)), 0o600); err != nil {
		return nil, err
	}
	const spawnTimeout = 20 * time.Second
	spawnCtx, cancelSpawn := context.WithTimeout(ctx, spawnTimeout)
	_, err = c.Do(spawnCtx, "spawn --mark "+editorMark+" foot -e nvim -u "+rc+" --noplugin -i NONE -n -c startinsert "+doc,
		control.WithUntil(control.WindowMappedMark(editorMark)), control.Timeout(spawnTimeout))
	cancelSpawn()
	if err != nil {
		return nil, fmt.Errorf("headless: spawn editor: %w", mapErr(err))
	}
	ws := newWorkspace(c, s, fifo, doc, w.Opts.ResultDir, slices.Contains(hello.Caps, "capture"))
	ws.id = s.ID
	ws.resultDirErr = w.Opts.ResultDirErr
	if err := waitSignal(ctx, fifo, ws.events, "ready", 10*time.Second); err != nil {
		return nil, fmt.Errorf("headless: waiting for editor: %w", err)
	}
	if w.Opts.OnSession != nil {
		w.Opts.OnSession(s)
	}
	return ws, nil
}

func checkCaps(hello control.Hello, vision bool) error {
	required := []string{"read", "input"}
	if vision {
		required = append(required, "capture")
	}
	for _, cap := range required {
		if !slices.Contains(hello.Caps, cap) {
			return fmt.Errorf("%w: session lacks %s", domain.ErrCapabilityMissing, cap)
		}
	}
	if !slices.ContainsFunc(hello.Commands, func(c control.Command) bool { return c.Name == "spawn" }) {
		return fmt.Errorf("%w: session lacks spawn", domain.ErrCapabilityMissing)
	}
	return nil
}

func validPath(path string) error {
	if strings.ContainsAny(path, " \t\n;") {
		return fmt.Errorf("headless: invalid workspace path %q: %w", path, control.ErrInvalidArgument)
	}
	return nil
}

func waitSignal(ctx context.Context, fifo *os.File, events *bufio.Reader, want string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := fifo.SetReadDeadline(deadline); err != nil {
		return err
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = fifo.SetReadDeadline(time.Now()); close(done) })
	defer func() {
		if !stop() {
			<-done
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	line, err := events.ReadString('\n')
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(line); got != want {
		return fmt.Errorf("headless: editor signal %q, want %q", got, want)
	}
	return nil
}

func editorRC(fifo string) string {
	return fmt.Sprintf(`set nomodeline noexrc shell=/bin/false keywordprg= noswapfile nobackup nowritebackup mouse= shortmess+=I wrap linebreak
autocmd UIEnter * call writefile(['ready'], '%s')
autocmd BufWritePost * call writefile(['saved'], '%s')
inoremap <F2> <Cmd>write<CR>
inoremap <Esc> <Nop>
inoremap <C-c> <Nop>
inoremap <C-r> <Nop>
inoremap <C-o> <Nop>
inoremap <C-\> <Nop>
inoremap <C-v> <Nop>
inoremap <C-k> <Nop>
noremap : <Nop>
noremap ! <Nop>
noremap Q <Nop>
noremap gQ <Nop>
noremap K <Nop>
noremap gx <Nop>
noremap gf <Nop>
noremap ZZ <Nop>
noremap ZQ <Nop>
noremap q <Nop>
noremap @ <Nop>
`, fifo, fifo)
}
