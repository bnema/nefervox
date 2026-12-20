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
type Spawner struct {
	Log           zerowrap.Logger
	CredentialEnv string
}

func (s Spawner) Spawn(entry Entry, display string) (int, error) {
	if len(entry.argv) == 0 || display == "" {
		return 0, errors.New("missing application command or Wayland display")
	}
	cmd := exec.Command(entry.argv[0], entry.argv[1:]...)
	cmd.Dir = entry.cwd
	cmd.Env = launchEnv(os.Environ(), display, s.CredentialEnv)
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

func launchEnv(inherited []string, display, credentialEnv string) []string {
	env := make([]string, 0, len(inherited)+1)
	for _, item := range inherited {
		key, _, ok := strings.Cut(item, "=")
		upper := strings.ToUpper(key)
		if !ok || key == credentialEnv || strings.Contains(upper, "API_KEY") || strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") {
			continue
		}
		switch key {
		case "HOME", "USER", "LOGNAME", "PATH", "SHELL", "LANG", "LANGUAGE", "TZ",
			"XDG_RUNTIME_DIR", "XDG_DATA_HOME", "XDG_DATA_DIRS", "XDG_CONFIG_HOME", "XDG_CONFIG_DIRS", "XDG_CACHE_HOME", "XDG_STATE_HOME",
			"XDG_CURRENT_DESKTOP", "XDG_SESSION_TYPE", "XDG_SESSION_DESKTOP", "DBUS_SESSION_BUS_ADDRESS",
			"QT_QPA_PLATFORM", "QT_QPA_PLATFORMTHEME", "QT_STYLE_OVERRIDE", "GTK_THEME", "MOZ_ENABLE_WAYLAND", "XCURSOR_THEME", "XCURSOR_SIZE":
			env = append(env, item)
		default:
			if strings.HasPrefix(key, "LC_") {
				env = append(env, item)
			}
		}
	}
	return append(env, "WAYLAND_DISPLAY="+display)
}
