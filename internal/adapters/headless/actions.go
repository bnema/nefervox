package headless

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"bnema.dev/libnefer/control"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

const requestTimeout = 10 * time.Second

var (
	_ ports.Workspaces = (*Workspaces)(nil)
	_ ports.Workspace  = (*workspace)(nil)
)

type workspace struct {
	client             *control.Client
	sess               io.Closer
	fifo               *os.File
	events             *bufio.Reader
	id, doc, resultDir string
	resultDirErr       error
	capture            bool
	savePending        bool
	closeOnce          sync.Once
	closeErr           error
}

func newWorkspace(c *control.Client, sess io.Closer, fifo *os.File, doc, resultDir string, capture bool) *workspace {
	return &workspace{client: c, sess: sess, fifo: fifo, events: bufio.NewReader(fifo), doc: doc, resultDir: resultDir, capture: capture}
}

func (w *workspace) Type(ctx context.Context, text string) (domain.Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	rep, err := w.client.Type(ctx, text, control.Timeout(requestTimeout))
	return observe(rep.State), mapErr(err)
}

func (w *workspace) Key(ctx context.Context, key string) (domain.Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	rep, err := w.client.Key(ctx, key, control.Timeout(requestTimeout))
	return observe(rep.State), mapErr(err)
}

func observe(s control.State) domain.Observation {
	return domain.Observation{EditorFocused: s.Window != nil && slices.Contains(s.Window.Marks, editorMark), Windows: len(s.Windows)}
}

func (w *workspace) Document(ctx context.Context) (string, error) {
	// An uncertain F2 may still write its acknowledgement. Consume it before
	// sending another F2; if it never arrives, fail closed without saving again.
	if w.savePending {
		if err := waitSignal(ctx, w.fifo, w.events, "saved", 5*time.Second); err != nil {
			return "", mapErr(err)
		}
		w.savePending = false
	}
	obs, err := w.Key(ctx, "F2")
	if err != nil {
		w.savePending = errors.Is(err, domain.ErrActionUncertain)
		return "", err
	}
	w.savePending = true
	if !obs.EditorFocused {
		return "", domain.ErrUnexpectedState
	}
	if err := waitSignal(ctx, w.fifo, w.events, "saved", 5*time.Second); err != nil {
		return "", mapErr(err)
	}
	w.savePending = false
	f, err := os.Open(w.doc)
	if err != nil {
		return "", mapErr(err)
	}
	defer f.Close()
	const maxDocument = 64 * 1024
	data, err := io.ReadAll(io.LimitReader(f, maxDocument+1))
	if err != nil {
		return "", mapErr(err)
	}
	if len(data) > maxDocument {
		return "", fmt.Errorf("%w: document exceeds 64 KiB", domain.ErrActionFailed)
	}
	return string(data), nil
}

func (w *workspace) Look(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	shots, err := w.client.Shot(ctx, nil, true, requestTimeout)
	if err != nil {
		return nil, mapErr(err)
	}
	if len(shots) == 0 || len(shots[0].PNG) == 0 {
		return nil, fmt.Errorf("%w: no screenshot", domain.ErrActionFailed)
	}
	return shots[0].PNG, nil
}

func (w *workspace) Keep(ctx context.Context) (string, error) {
	return w.keep(ctx, os.Rename, os.RemoveAll)
}

func (w *workspace) keep(ctx context.Context, rename func(string, string) error, removeAll func(string) error) (_ string, err error) {
	if w.resultDirErr != nil {
		return "", w.resultDirErr
	}
	if w.resultDir == "" {
		return "", fmt.Errorf("%w: no result directory", domain.ErrActionFailed)
	}
	doc, err := w.Document(ctx)
	if err != nil {
		return "", err
	}
	var png []byte
	if w.capture {
		png, err = w.Look(ctx)
		if err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(w.resultDir, 0o700); err != nil {
		return "", fmt.Errorf("%w: create result directory: %w", domain.ErrActionFailed, err)
	}
	staging, err := os.MkdirTemp(w.resultDir, ".staging-")
	if err != nil {
		return "", fmt.Errorf("%w: stage result: %w", domain.ErrActionFailed, err)
	}
	published := false
	defer func() {
		if !published {
			if cleanupErr := removeAll(staging); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("%w: remove staged result: %w", domain.ErrActionFailed, cleanupErr))
			}
		}
	}()
	if err := os.WriteFile(filepath.Join(staging, "document.txt"), []byte(doc), 0o600); err != nil {
		return "", fmt.Errorf("%w: write document: %w", domain.ErrActionFailed, err)
	}
	if w.capture {
		if err := os.WriteFile(filepath.Join(staging, "screen.png"), png, 0o600); err != nil {
			return "", fmt.Errorf("%w: write screenshot: %w", domain.ErrActionFailed, err)
		}
	}
	dir := filepath.Join(w.resultDir, time.Now().UTC().Format("20060102-150405")+"-"+w.id)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := rename(staging, dir); err != nil {
		return "", fmt.Errorf("%w: publish result: %w", domain.ErrActionFailed, err)
	}
	published = true
	return dir, nil
}

func (w *workspace) Close() error {
	w.closeOnce.Do(func() { w.closeErr = errors.Join(w.client.Close(), w.fifo.Close(), w.sess.Close()) })
	return w.closeErr
}

func mapErr(err error) error {
	var reply *control.Error
	switch {
	case err == nil, errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, control.ErrTimeout):
		return fmt.Errorf("%w: %w", domain.ErrActionUncertain, control.ErrTimeout)
	case errors.As(err, &reply):
		return fmt.Errorf("%w: %w", domain.ErrActionFailed, &control.Error{Code: reply.Code})
	default:
		return fmt.Errorf("%w: %w", domain.ErrSessionLost, err)
	}
}
