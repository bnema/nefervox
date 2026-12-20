package gui

import (
	"fmt"
	"os"
	"strconv"

	"bnema.dev/zerowrap"
	"golang.org/x/sys/unix"

	"bnema.dev/nefervox/internal/domain"
)

// overlayCSS colors the report's Markdown spans. nefergui reads span colors
// from the stylesheet only; every other overlay style is inline.
const overlayCSS = `
span.md-strong { color: #ffffff; }
span.md-code { color: #e0b97a; }
span.md-link { color: #8ab4f8; }
`

// styleFile is the overlay stylesheet, held in a sealed memfd while the
// overlay runs: renderers may be rebuilt and read it again. A zero
// styleFile has no stylesheet.
type styleFile struct {
	path string
	fd   int
}

// stylesheet opens the overlay stylesheet. A failure is logged and leaves
// the overlay without one: Markdown still renders, its spans uncolored.
func stylesheet(log zerowrap.Logger) styleFile {
	f, err := openStylesheet()
	return styleOrNone(log, f, err)
}

// styleOrNone logs a failed stylesheet and falls back to none. Error text
// only goes to debug lines.
func styleOrNone(log zerowrap.Logger, f styleFile, err error) styleFile {
	if err == nil {
		return f
	}
	class := rootErrorClass(err)
	log.Warn().Str("component", "overlay").Str("err", class).Msg("overlay stylesheet")
	log.Debug().Str("component", "overlay").Str("err", class).Str("err_text", err.Error()).Msg("overlay stylesheet error detail")
	return styleFile{}
}

func (f styleFile) close(log zerowrap.Logger) {
	if f.path == "" {
		return
	}
	if err := unix.Close(f.fd); err != nil {
		log.Warn().Str("component", "overlay").Str("err", domain.ErrorClass(err)).Msg("overlay stylesheet close")
	}
}

// openStylesheet writes overlayCSS to a sealed memfd; its path is
// /proc/self/fd/N, read back once so renderers can load it.
func openStylesheet() (styleFile, error) {
	fd, err := unix.MemfdCreate("nefervox-overlay-css", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return styleFile{}, fmt.Errorf("stylesheet memfd: %w", err)
	}
	data := []byte(overlayCSS)
	n, err := unix.Write(fd, data)
	if err == nil && n != len(data) {
		err = fmt.Errorf("short write (%d of %d bytes)", n, len(data))
	}
	if err == nil {
		_, err = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL)
	}
	if err != nil {
		_ = unix.Close(fd)
		return styleFile{}, fmt.Errorf("stylesheet write: %w", err)
	}
	path := "/proc/self/fd/" + strconv.Itoa(fd)
	if _, err := os.ReadFile(path); err != nil {
		_ = unix.Close(fd)
		return styleFile{}, fmt.Errorf("stylesheet read: %w", err)
	}
	return styleFile{path: path, fd: fd}, nil
}
