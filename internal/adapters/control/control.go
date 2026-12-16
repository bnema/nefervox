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

// ErrBusy means the instance's command queue stayed full.
var ErrBusy = errors.New("nefervox is busy: command queue full")

const (
	queueSize   = 32
	readTimeout = 250 * time.Millisecond
	pushTimeout = 250 * time.Millisecond

	replyOK      = "ok"
	replyBusy    = "busy"
	replyUnknown = "unknown"
)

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
	s = &Server{lock: f, ln: ln, cmds: make(chan domain.Command, queueSize), path: p.Socket}
	go s.serve()
	return s, true, nil
}

// Commands delivers received commands.
func (s *Server) Commands() <-chan domain.Command { return s.cmds }

// serve reads each command in the accept loop, so commands keep the order
// of their connections. A slow client holds the loop for at most readTimeout.
func (s *Server) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.handle(c)
	}
}

// handle reads one command line, queues it and replies. When the queue stays
// full for pushTimeout it replies "busy": a press is never dropped silently.
func (s *Server) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(readTimeout))
	line, _ := bufio.NewReader(c).ReadString('\n')
	_ = c.SetWriteDeadline(time.Now().Add(time.Second))
	cmd, ok := parse(strings.TrimSpace(line))
	if !ok {
		_, _ = c.Write([]byte(replyUnknown + "\n"))
		return
	}
	if !s.push(cmd) {
		_, _ = c.Write([]byte(replyBusy + "\n"))
		return
	}
	_, _ = c.Write([]byte(replyOK + "\n"))
}

func (s *Server) push(cmd domain.Command) bool {
	select {
	case s.cmds <- cmd:
		return true
	default:
	}
	t := time.NewTimer(pushTimeout)
	defer t.Stop()
	select {
	case s.cmds <- cmd:
		return true
	case <-t.C:
		return false
	}
}

// Close stops listening and releases the lock.
func (s *Server) Close() error {
	err := s.ln.Close() // removes the socket file
	return errors.Join(err, s.lock.Close())
}

// verbs maps wire names to commands, for both the server and Send.
var verbs = []struct {
	name string
	cmd  domain.Command
}{
	{"toggle", domain.CommandToggle},
	{"cancel", domain.CommandCancel},
	{"command", domain.CommandPress},
}

func parse(s string) (domain.Command, bool) {
	for _, v := range verbs {
		if v.name == s {
			return v.cmd, true
		}
	}
	return 0, false
}

func verbName(cmd domain.Command) (string, bool) {
	for _, v := range verbs {
		if v.cmd == cmd {
			return v.name, true
		}
	}
	return "", false
}

// Send delivers a command to the running instance. It retries briefly: the
// instance may hold the lock but not listen yet.
func Send(p Paths, cmd domain.Command) error {
	name, ok := verbName(cmd)
	if !ok {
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
		return exchange(c, name)
	}
	return fmt.Errorf("%w: %v", ErrNotRunning, last)
}

// exchange sends one verb and interprets the reply.
func exchange(c net.Conn, name string) error {
	_ = c.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write([]byte(name + "\n")); err != nil {
		return err
	}
	reply, _ := bufio.NewReader(c).ReadString('\n')
	switch strings.TrimSpace(reply) {
	case replyOK:
		return nil
	case replyBusy:
		return ErrBusy
	}
	return errors.New("instance did not accept the command")
}
