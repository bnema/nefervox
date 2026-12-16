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
	cmds chan domain.Press
	// pending holds accepted connections, in accept order, with their
	// arrival time. One goroutine drains it, so presses keep their order.
	pending chan accepted
	path    string
}

type accepted struct {
	conn net.Conn
	at   time.Time
}

func newServer(lock *os.File, ln net.Listener, path string) *Server {
	return &Server{lock: lock, ln: ln, path: path,
		cmds: make(chan domain.Press, queueSize), pending: make(chan accepted, queueSize)}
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
	s = newServer(f, ln, p.Socket)
	go s.accept()
	go s.drain()
	return s, true, nil
}

// Commands delivers received commands.
// Each carries the time its connection was accepted.
func (s *Server) Commands() <-chan domain.Press { return s.cmds }

// accept only accepts and stamps: the arrival time is taken before anything
// can wait, so a slow earlier connection does not delay it. When pending is
// full the connection gets "busy" at once.
func (s *Server) accept() {
	defer close(s.pending)
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.enqueue(c)
	}
}

// enqueue stamps the arrival time and queues the connection for drain.
func (s *Server) enqueue(c net.Conn) {
	at := time.Now()
	select {
	case s.pending <- accepted{conn: c, at: at}:
	default:
		go func() {
			defer c.Close()
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = c.Write([]byte(replyBusy + "\n"))
		}()
	}
}

// drain handles accepted connections one at a time, in order. A slow client
// holds it for at most readTimeout.
func (s *Server) drain() {
	for a := range s.pending {
		s.handle(a.conn, a.at)
	}
}

// handle reads one command line, queues it stamped with at and replies. When
// the queue stays full for pushTimeout it replies "busy": a press is never
// dropped silently.
func (s *Server) handle(c net.Conn, at time.Time) {
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(readTimeout))
	line, _ := bufio.NewReader(c).ReadString('\n')
	_ = c.SetWriteDeadline(time.Now().Add(time.Second))
	cmd, ok := parse(strings.TrimSpace(line))
	if !ok {
		_, _ = c.Write([]byte(replyUnknown + "\n"))
		return
	}
	if !s.push(domain.Press{Cmd: cmd, At: at}) {
		_, _ = c.Write([]byte(replyBusy + "\n"))
		return
	}
	_, _ = c.Write([]byte(replyOK + "\n"))
}

func (s *Server) push(cmd domain.Press) bool {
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
