// Package control makes nefervox single-instance. The first process takes a
// lock and listens on a unix socket; later invocations send it a command.
package control

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"bnema.dev/nefervox/internal/domain"
)

// ErrNotRunning means no instance answered.
var ErrNotRunning = errors.New("no nefervox instance is running")

// Paths are the lock and socket files.
type Paths struct{ Lock, Socket string }

// DefaultPaths live in $XDG_RUNTIME_DIR (private to the user).
func DefaultPaths() Paths {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	return Paths{Lock: filepath.Join(dir, "nefervox.lock"), Socket: filepath.Join(dir, "nefervox.sock")}
}

// Server receives commands for the running instance.
type Server struct {
	lock *os.File
	ln   net.Listener
	cmds chan domain.Command
	path string
}

// Listen takes the instance lock. ok is false when another instance holds
// it; err reports a real failure.
func Listen(p Paths) (s *Server, ok bool, err error) {
	f, err := os.OpenFile(p.Lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	_ = os.Remove(p.Socket) // stale: the lock proves no one serves it
	ln, err := net.Listen("unix", p.Socket)
	if err != nil {
		f.Close()
		return nil, false, err
	}
	s = &Server{lock: f, ln: ln, cmds: make(chan domain.Command, 4), path: p.Socket}
	go s.serve()
	return s, true, nil
}

// Commands delivers received commands.
func (s *Server) Commands() <-chan domain.Command { return s.cmds }

func (s *Server) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(time.Second))
			line, _ := bufio.NewReader(c).ReadString('\n')
			if cmd, ok := parse(strings.TrimSpace(line)); ok {
				select {
				case s.cmds <- cmd:
					_, _ = c.Write([]byte("ok\n"))
				default:
				}
			}
		}()
	}
}

// Close stops listening and releases the lock.
func (s *Server) Close() error {
	err := s.ln.Close() // removes the socket file
	return errors.Join(err, s.lock.Close())
}

func parse(s string) (domain.Command, bool) {
	switch s {
	case "toggle":
		return domain.CommandToggle, true
	case "cancel":
		return domain.CommandCancel, true
	}
	return 0, false
}

// Send delivers a command to the running instance. It retries briefly: the
// instance may hold the lock but not listen yet.
func Send(p Paths, cmd domain.Command) error {
	name := map[domain.Command]string{domain.CommandToggle: "toggle", domain.CommandCancel: "cancel"}[cmd]
	if name == "" {
		return fmt.Errorf("unknown command %d", cmd)
	}
	var last error
	for range 20 {
		c, err := net.DialTimeout("unix", p.Socket, 200*time.Millisecond)
		if err != nil {
			last = err
			time.Sleep(25 * time.Millisecond)
			continue
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(time.Second))
		if _, err := c.Write([]byte(name + "\n")); err != nil {
			return err
		}
		reply, _ := bufio.NewReader(c).ReadString('\n')
		if strings.TrimSpace(reply) != "ok" {
			return errors.New("instance did not accept the command")
		}
		return nil
	}
	return fmt.Errorf("%w: %v", ErrNotRunning, last)
}
