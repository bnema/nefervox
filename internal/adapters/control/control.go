// Package control makes nefervox single-instance. The first process takes a
// lock and listens on a unix socket; later invocations send it a command.
package control

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"bnema.dev/nefervox/internal/domain"
)

// ErrNotRunning means no instance answered.
var ErrNotRunning = errors.New("no nefervox instance is running")

// ErrBusy means the instance's command queue stayed full, or the request
// waited too long to be applied before the client gave up.
var ErrBusy = errors.New("nefervox is busy")

// ErrRejected means the instance answered, and refused the command.
var ErrRejected = errors.New("instance rejected the command")

const (
	queueSize   = 32
	readTimeout = 250 * time.Millisecond
	pushTimeout = 250 * time.Millisecond
	// exchangeTimeout is the age after which the server no longer applies a
	// press (see handle).
	exchangeTimeout = time.Second
	// clientMargin is how much longer than exchangeTimeout a client waits.
	// The client's deadline starts before the server accepts, and the reply
	// still has to be written. The margin covers both, as long as the accept
	// delay (dial, accept) plus the reply write stay under clientMargin: then
	// a press applied at the limit is still acknowledged.
	clientMargin  = 250 * time.Millisecond
	clientTimeout = exchangeTimeout + clientMargin
	// maxFrame bounds a request or a reply line, newline included.
	maxFrame = 64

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

	done chan struct{} // closed by Close
	wg   sync.WaitGroup
	mu   sync.Mutex // guards closed, active and sends to pending
	// closed stops admission; active is the connection being handled.
	closed bool
	active net.Conn

	hooks hooks
}

// hooks let tests observe shutdown ordering and blocked pushes.
type hooks struct {
	pushBlocked  func() // a push found the queue full and is about to wait
	beforeUnlock func() // Close joined its goroutines, before releasing the lock
}

type accepted struct {
	conn net.Conn
	at   time.Time
}

func newServer(lock *os.File, ln net.Listener, path string, h hooks) *Server {
	return &Server{lock: lock, ln: ln, path: path, hooks: h, done: make(chan struct{}),
		cmds: make(chan domain.Press, queueSize), pending: make(chan accepted, queueSize)}
}

// Listen takes the instance lock. ok is false when another instance holds
// it; err reports a real failure.
func Listen(p Paths) (s *Server, ok bool, err error) { return listen(p, hooks{}) }

func listen(p Paths, h hooks) (s *Server, ok bool, err error) {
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
	s = newServer(f, ln, p.Socket, h)
	s.wg.Go(s.accept)
	s.wg.Go(s.drain)
	return s, true, nil
}

// Commands delivers received commands, each stamped with the time its
// connection was accepted.
func (s *Server) Commands() <-chan domain.Press { return s.cmds }

// accept only accepts and stamps: the arrival time is taken before anything
// can wait, so a slow earlier connection does not delay it.
func (s *Server) accept() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.enqueue(c)
	}
}

// enqueue stamps the arrival time and queues the connection for drain. When
// pending is full the connection gets "busy" at once; after Close it is
// dropped.
func (s *Server) enqueue(c net.Conn) {
	at := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		c.Close()
		return
	}
	select {
	case s.pending <- accepted{conn: c, at: at}:
	default:
		// mu is held and closed is false, so Close has not started waiting.
		s.wg.Go(func() {
			defer c.Close()
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = c.Write([]byte(replyBusy + "\n"))
		})
	}
}

// drain handles accepted connections one at a time, in order. After Close it
// closes the connections still queued.
func (s *Server) drain() {
	for {
		select {
		case <-s.done:
			// Close set closed under mu before closing done, so enqueue adds
			// nothing more: this sweep sees every queued connection.
			for {
				select {
				case a := <-s.pending:
					a.conn.Close()
				default:
					return
				}
			}
		case a := <-s.pending:
			s.handle(a.conn, a.at)
		}
	}
}

// setActive registers c as the connection being handled; false after Close.
func (s *Server) setActive(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.active = c
	return true
}

func (s *Server) clearActive() {
	s.mu.Lock()
	s.active = nil
	s.mu.Unlock()
}

// readFrame reads one newline-terminated line of at most maxFrame bytes. A
// partial line, an oversize line or a read error is an error.
func readFrame(c net.Conn) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(c, maxFrame)).ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(line, "\n"), nil
}

// handle reads one command line, queues it stamped with at and replies. A
// press is applied only while its client still waits: when the client could
// have given up before the push ends, it gets "busy" and the press is never
// queued.
func (s *Server) handle(c net.Conn, at time.Time) {
	defer c.Close()
	if !s.setActive(c) {
		return
	}
	defer s.clearActive()
	_ = c.SetReadDeadline(time.Now().Add(readTimeout))
	line, err := readFrame(c)
	_ = c.SetWriteDeadline(time.Now().Add(time.Second))
	if err != nil {
		_, _ = c.Write([]byte(replyUnknown + "\n"))
		return
	}
	cmd, ok := parse(strings.TrimSpace(line))
	if !ok {
		_, _ = c.Write([]byte(replyUnknown + "\n"))
		return
	}
	if time.Since(at)+pushTimeout > exchangeTimeout || !s.push(domain.Press{Cmd: cmd, At: at}) {
		select {
		case <-s.done: // shutting down: the connection is already closed
		default:
			_, _ = c.Write([]byte(replyBusy + "\n"))
		}
		return
	}
	_, _ = c.Write([]byte(replyOK + "\n"))
}

// push queues p, waiting up to pushTimeout for room. It gives up at Close.
func (s *Server) push(p domain.Press) bool {
	select {
	case <-s.done:
		return false
	default:
	}
	select {
	case s.cmds <- p:
		return true
	default:
	}
	if s.hooks.pushBlocked != nil {
		s.hooks.pushBlocked()
	}
	t := time.NewTimer(pushTimeout)
	defer t.Stop()
	select {
	case s.cmds <- p:
		return true
	case <-t.C:
		return false
	case <-s.done:
		return false
	}
}

// Close stops admitting connections, interrupts the active one and the push
// in flight, closes the queued ones, waits for the accept and drain
// goroutines, and only then releases the lock.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.done)
	if s.active != nil {
		s.active.Close()
	}
	s.mu.Unlock()

	var err error
	if s.ln != nil {
		err = s.ln.Close() // removes the socket file
	}
	s.wg.Wait()
	if s.hooks.beforeUnlock != nil {
		s.hooks.beforeUnlock()
	}
	if s.lock != nil {
		err = errors.Join(err, s.lock.Close())
	}
	return err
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

// exchange sends one verb and interprets the reply. A transport failure
// (timeout, closed connection, partial reply) is wrapped and is not an
// explicit rejection: the press may or may not have been applied.
func exchange(c net.Conn, name string) error {
	_ = c.SetDeadline(time.Now().Add(clientTimeout))
	if _, err := c.Write([]byte(name + "\n")); err != nil {
		return fmt.Errorf("send command: %w", err)
	}
	reply, err := readFrame(c)
	if err != nil {
		return fmt.Errorf("read reply: %w", err)
	}
	switch reply {
	case replyOK:
		return nil
	case replyBusy:
		return ErrBusy
	}
	return fmt.Errorf("%w: %q", ErrRejected, reply)
}
