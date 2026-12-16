package headless

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"bnema.dev/libnefer/control"
	"bnema.dev/libnefer/control/controltest"
	"bnema.dev/libnefer/control/unixsock"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
	iomocks "bnema.dev/nefervox/internal/mocks/io"
)

func testWorkspace(t *testing.T) (*workspace, *controltest.Server) {
	t.Helper()
	srv := controltest.NewServer(t, "demo")
	c, err := unixsock.Dial(context.Background(), "demo", control.WithRuntimeDir(srv.RuntimeDir()))
	require.NoError(t, err)
	dir := t.TempDir()
	path := filepath.Join(dir, "events.fifo")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	fifo, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	sess := iomocks.NewMockCloser(t)
	sess.EXPECT().Close().Return(nil).Once()
	w := newWorkspace(c, sess, fifo, filepath.Join(dir, "document.txt"), filepath.Join(dir, "results"), true)
	w.id = "demo"
	t.Cleanup(func() { require.NoError(t, w.Close()) })
	return w, srv
}

func TestWorkspaceInput(t *testing.T) {
	w, srv := testWorkspace(t)
	ctx := context.Background()
	for _, marks := range [][]string{{editorMark}, nil} {
		win := control.Window{ID: 1, Marks: marks}
		srv.Handle(control.OpInject, func(control.Request) control.Reply {
			return control.Reply{OK: true, Done: control.Presented, State: control.State{Window: &win, Windows: []control.Window{win}}}
		})
		obs, err := w.Type(ctx, "note")
		require.NoError(t, err)
		require.Equal(t, domain.Observation{EditorFocused: marks != nil, Windows: 1}, obs)
		obs, err = w.Key(ctx, "Return")
		require.NoError(t, err)
		require.Equal(t, domain.Observation{EditorFocused: marks != nil, Windows: 1}, obs)
	}
	for _, tc := range []struct {
		code string
		want error
	}{{"timeout", domain.ErrActionUncertain}, {"bad-request", domain.ErrActionFailed}} {
		srv.Handle(control.OpInject, func(control.Request) control.Reply { return control.Reply{ErrorCode: tc.code} })
		_, err := w.Type(ctx, "note")
		require.ErrorIs(t, err, tc.want)
	}
	srv.SetBehavior(control.OpInject, controltest.Behavior{Garbage: true})
	_, err := w.Type(ctx, "note")
	require.ErrorIs(t, err, domain.ErrSessionLost)
	_, err = w.Key(ctx, "Return")
	require.ErrorIs(t, err, domain.ErrSessionLost)
}

// The wire server's handler runs in its own goroutine and signals only after
// the document is written, like the editor's BufWritePost callback.
func scriptSave(srv *controltest.Server, w *workspace, text string) {
	srv.Handle(control.OpInject, func(control.Request) control.Reply {
		if err := os.WriteFile(w.doc, []byte(text), 0o600); err != nil {
			return control.Reply{ErrorCode: "bad-request", Detail: err.Error()}
		}
		if _, err := w.fifo.WriteString("saved\n"); err != nil {
			return control.Reply{ErrorCode: "bad-request", Detail: err.Error()}
		}
		return control.Reply{OK: true, Done: control.Presented, State: control.State{Window: &control.Window{ID: 1, Marks: []string{editorMark}}}}
	})
}

func TestWorkspaceDocument(t *testing.T) {
	w, srv := testWorkspace(t)
	scriptSave(srv, w, "note\n")
	text, err := w.Document(context.Background())
	require.NoError(t, err)
	require.Equal(t, "note\n", text)
	scriptSave(srv, w, strings.Repeat("x", 64*1024+1))
	_, err = w.Document(context.Background())
	require.ErrorIs(t, err, domain.ErrActionFailed)
}

func TestWorkspaceKeepAndClose(t *testing.T) {
	w, srv := testWorkspace(t)
	scriptSave(srv, w, "note\n")
	png := []byte("inline screenshot")
	srv.Handle(control.OpShot, func(control.Request) control.Reply {
		return control.Reply{OK: true, Done: control.Presented, Shots: []control.Shot{{PNG: png}}}
	})
	dir, err := w.Keep(context.Background())
	require.NoError(t, err)
	require.Equal(t, w.resultDir, filepath.Dir(dir))
	require.Regexp(t, `^\d{8}-\d{6}-demo$`, filepath.Base(dir))
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	for name, want := range map[string][]byte{"document.txt": []byte("note\n"), "screen.png": png} {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, data)
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	require.NoError(t, w.Close())
	require.NoError(t, w.Close())
}

func TestWorkspaceKeepReturnsResultPathError(t *testing.T) {
	pathErr := errors.New("no state directory")
	w := &workspace{resultDirErr: pathErr}
	dir, err := w.Keep(context.Background())
	require.Empty(t, dir)
	require.Equal(t, pathErr, err)
	require.ErrorIs(t, err, pathErr)
}

func TestWorkspaceDocumentRejectsUnexpectedFocus(t *testing.T) {
	w, srv := testWorkspace(t)
	srv.Handle(control.OpInject, func(control.Request) control.Reply {
		return control.Reply{OK: true, Done: control.Presented, State: control.State{Window: &control.Window{ID: 2}}}
	})
	text, err := w.Document(context.Background())
	require.ErrorIs(t, err, domain.ErrUnexpectedState)
	require.Empty(t, text)
}

func TestWorkspaceKeepCanceledDuringShot(t *testing.T) {
	w, srv := testWorkspace(t)
	scriptSave(srv, w, "note\n")
	require.NoError(t, os.Mkdir(w.resultDir, 0o700))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.Handle(control.OpShot, func(control.Request) control.Reply {
		cancel()
		return control.Reply{OK: true, Done: control.Presented, Shots: []control.Shot{{PNG: []byte("shot")}}}
	})
	dir, err := w.Keep(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, dir)
	entries, err := os.ReadDir(w.resultDir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestWorkspaceKeepLocalFailure(t *testing.T) {
	w, srv := testWorkspace(t)
	scriptSave(srv, w, "note\n")
	w.capture = false
	// A file at the result directory path prevents any artifact writes.
	require.NoError(t, os.WriteFile(w.resultDir, nil, 0o600))
	dir, err := w.Keep(context.Background())
	require.ErrorIs(t, err, domain.ErrActionFailed)
	require.NotErrorIs(t, err, domain.ErrSessionLost)
	require.Empty(t, dir)
}

func TestWorkspaceSilentServerDeadline(t *testing.T) {
	w, srv := testWorkspace(t)
	srv.SetBehavior(control.OpInject, controltest.Behavior{Silent: true})
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout+5*time.Second)
	defer cancel()
	start := time.Now()
	_, err := w.Type(ctx, "note")
	require.ErrorIs(t, err, domain.ErrSessionLost)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), requestTimeout+2*time.Second)
	_, err = w.Key(context.Background(), "Return")
	require.ErrorIs(t, err, control.ErrClosed)
}

func TestWorkspaceUncertainSaveDoesNotReuseAcknowledgement(t *testing.T) {
	w, srv := testWorkspace(t)
	srv.Handle(control.OpInject, func(control.Request) control.Reply {
		_, err := w.fifo.WriteString("saved\n")
		if err != nil {
			return control.Reply{ErrorCode: "bad-request", Detail: err.Error()}
		}
		return control.Reply{ErrorCode: "timeout"}
	})
	_, err := w.Document(context.Background())
	require.ErrorIs(t, err, domain.ErrActionUncertain)
	// A successful control reply without a second acknowledgement must not
	// let Document return the previously saved contents.
	require.NoError(t, os.WriteFile(w.doc, []byte("old"), 0o600))
	srv.Handle(control.OpInject, func(control.Request) control.Reply {
		return control.Reply{OK: true, Done: control.Presented, State: control.State{Window: &control.Window{ID: 1, Marks: []string{editorMark}}}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	text, err := w.Document(ctx)
	require.Error(t, err)
	require.Empty(t, text)
	require.Len(t, srv.Requests(), 3) // hello and two distinct F2 requests
}

func TestWorkspaceKeepReportsPublicationAndCleanupFailures(t *testing.T) {
	w, srv := testWorkspace(t)
	scriptSave(srv, w, "note\n")
	w.capture = false
	publishErr := errors.New("publication failed")
	cleanupErr := errors.New("cleanup failed")
	var staged string
	dir, err := w.keep(context.Background(), func(from, _ string) error {
		staged = from
		require.FileExists(t, filepath.Join(from, "document.txt"))
		return publishErr
	}, func(path string) error {
		require.NotEmpty(t, staged)
		require.Equal(t, staged, path)
		return cleanupErr
	})
	require.Empty(t, dir)
	require.ErrorIs(t, err, domain.ErrActionFailed)
	require.ErrorIs(t, err, publishErr)
	require.ErrorIs(t, err, cleanupErr)
}
