package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
)

// parseAgentArgs reads `agent [--desktop] TEXT`; args start after "agent".
func parseAgentArgs(args []string) (domain.CommandMode, string, error) {
	mode := domain.ModeHeadless
	if len(args) > 0 && args[0] == "--desktop" {
		mode, args = domain.ModeDesktop, args[1:]
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "--") {
		return domain.ModeNone, "", errAgentUsage
	}
	return mode, args[0], nil
}

// ttyConfirmer asks on the controlling terminal. Without one, it declines:
// a script cannot approve an irreversible action.
type ttyConfirmer struct {
	open       func() (*os.File, error)
	isTerminal func(fd int) bool
	// joinTimeout bounds the wait for the reader after a cancel; zero
	// means one second.
	joinTimeout time.Duration
}

var _ ports.Confirmer = ttyConfirmer{}

func newTTYConfirmer() ttyConfirmer {
	return ttyConfirmer{
		open:       func() (*os.File, error) { return os.OpenFile("/dev/tty", os.O_RDWR, 0) },
		isTerminal: term.IsTerminal,
	}
}

// Confirm accepts y or yes; anything else, end of input or no terminal
// declines.
func (c ttyConfirmer) Confirm(ctx context.Context, req domain.ConfirmRequest) (bool, error) {
	tty, err := c.open()
	if err != nil {
		return false, nil
	}
	// Fd would switch the file to blocking mode, and Close could then no
	// longer end the read below.
	if !c.terminal(tty) {
		_ = tty.Close()
		return false, nil
	}
	if _, err := fmt.Fprintf(tty, "%s [y/N] ", req.Prompt); err != nil {
		_ = tty.Close()
		return false, nil
	}
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(tty).ReadString('\n')
		answer <- line
	}()
	// On a pollable terminal the reader ends before Confirm returns: Close
	// unblocks its read. A descriptor the runtime cannot poll is handled in
	// the cancel branch below.
	select {
	case line := <-answer:
		_ = tty.Close()
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return true, nil
		}
		return false, nil
	case <-ctx.Done():
		_ = tty.Close()
		// Close interrupts the read of a pollable terminal at once. On a
		// descriptor the runtime cannot poll, Close does not interrupt the
		// read: the fd stays open until the in-flight read returns, which
		// drops the last reference and closes it. Bound the wait, so such a
		// descriptor never hangs the command; the reader then ends with
		// its read or with the process.
		d := c.joinTimeout
		if d <= 0 {
			d = time.Second
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-answer:
		case <-timer.C:
		}
		return false, ctx.Err()
	}
}

func (c ttyConfirmer) terminal(f *os.File) bool {
	raw, err := f.SyscallConn()
	if err != nil {
		return false
	}
	is := false
	if err := raw.Control(func(fd uintptr) { is = c.isTerminal(int(fd)) }); err != nil {
		return false
	}
	return is
}

// stdioIsTerminal reports whether stdin and stdout are both terminals.
var stdioIsTerminal = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// textOnlyPlanner reports no vision, so the agent offers no look tool.
type textOnlyPlanner struct{ ports.Planner }

func (p textOnlyPlanner) Check() (bool, error) {
	_, err := p.Planner.Check()
	return false, err
}
