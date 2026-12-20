package apps

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"bnema.dev/zerowrap"
)

// Spawner starts catalog entries without a shell or a terminal.
type Spawner struct{ Log zerowrap.Logger }

func (s Spawner) Spawn(entry Entry, display string) (int, error) {
	if len(entry.argv) == 0 || display == "" {
		return 0, errors.New("missing application command or Wayland display")
	}
	cmd := exec.Command(entry.argv[0], entry.argv[1:]...)
	cmd.Dir = entry.cwd
	cmd.Env = launchEnv(os.Environ(), display)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// os/exec connects nil stdin, stdout and stderr to the null device.
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	log := s.Log.WithField(zerowrap.FieldComponent, "apps")
	go func() {
		err := cmd.Wait()
		log.Debug().Str("app_id", entry.ID).Int("pid", pid).Err(err).Msg("application process exited")
	}()
	return pid, nil
}

func launchEnv(inherited []string, display string) []string {
	env := make([]string, 0, len(inherited)+1)
	for _, item := range inherited {
		key, _, _ := strings.Cut(item, "=")
		// WAYLAND_SOCKET takes precedence over WAYLAND_DISPLAY in libwayland.
		if key != "WAYLAND_DISPLAY" && key != "WAYLAND_SOCKET" {
			env = append(env, item)
		}
	}
	return append(env, "WAYLAND_DISPLAY="+display)
}
