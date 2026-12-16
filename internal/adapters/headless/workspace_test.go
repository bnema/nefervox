package headless

import (
	"bnema.dev/libnefer/control"
	"bnema.dev/nefervox/internal/domain"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckMissingPrograms(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("NEFER"+"WL_BIN", "")
	before, err := filepath.Glob("/tmp/nvh-*")
	require.NoError(t, err)
	for _, bin := range []string{"", "/nonexistent"} {
		require.ErrorIs(t, (&Workspaces{Opts: Options{Bin: bin}}).Check(), domain.ErrCapabilityMissing)
	}
	after, err := filepath.Glob("/tmp/nvh-*")
	require.NoError(t, err)
	for _, path := range after {
		if !containsPath(before, path) {
			_, err := os.Stat(path)
			require.ErrorIs(t, err, os.ErrNotExist)
		}
	}
}
func containsPath(paths []string, path string) bool {
	for _, candidate := range paths {
		if candidate == path {
			return true
		}
	}
	return false
}
func TestCheckCaps(t *testing.T) {
	for _, tc := range []struct {
		name, caps        string
		spawn, vision, ok bool
	}{
		{"missing input", "read capture", true, true, false},
		{"missing spawn", "read input capture", false, true, false},
		{"missing capture", "read input", true, true, false},
		{"text only", "read input", true, false, true},
		{"full", "read input capture", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hello := control.Hello{Caps: strings.Fields(tc.caps)}
			if tc.spawn {
				hello.Commands = []control.Command{{Name: "spawn"}}
			}
			err := checkCaps(hello, tc.vision)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, domain.ErrCapabilityMissing)
			}
		})
	}
}
func TestEditorRC(t *testing.T) {
	require.Equal(t, `set nomodeline noexrc shell=/bin/false keywordprg= noswapfile nobackup nowritebackup mouse= shortmess+=I wrap linebreak
autocmd UIEnter * call writefile(['ready'], '/tmp/events.fifo')
autocmd BufWritePost * call writefile(['saved'], '/tmp/events.fifo')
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
`, editorRC("/tmp/events.fifo"))
}
func TestRejectUnsafeRoot(t *testing.T) {
	require.ErrorIs(t, validPath("/tmp/a;b"), control.ErrInvalidArgument)
}
