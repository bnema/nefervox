package vkbd

import (
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestSealKeymap(t *testing.T) {
	for _, tt := range []struct {
		name  string
		flags int
		want  error
	}{
		{name: "sealable", flags: unix.MFD_CLOEXEC | unix.MFD_ALLOW_SEALING},
		{name: "sealing not allowed", flags: unix.MFD_CLOEXEC, want: unix.EPERM},
		{name: "bad descriptor", flags: -1, want: unix.EBADF},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fd := -1
			if tt.flags >= 0 {
				var err error
				fd, err = unix.MemfdCreate("nefervox-seal-test", tt.flags)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, unix.Close(fd)) })
			}
			err := sealKeymap(fd)
			if tt.want == nil {
				require.NoError(t, err)
				seals, err := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0)
				require.NoError(t, err)
				require.Equal(t, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL, seals)
				return
			}
			require.ErrorIs(t, err, tt.want)
			require.ErrorContains(t, err, "seal keymap")
		})
	}
}
