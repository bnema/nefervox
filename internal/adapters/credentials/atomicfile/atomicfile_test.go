package atomicfile_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/adapters/credentials/atomicfile"
)

func TestWriteReplacesWithPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "auth.json")
	require.NoError(t, atomicfile.Write(path, []byte("old")))
	require.NoError(t, os.Chmod(path, 0o644))
	require.NoError(t, atomicfile.Write(path, []byte("new")))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new", string(data))
	st, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), st.Mode().Perm())
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temp file left")
}
