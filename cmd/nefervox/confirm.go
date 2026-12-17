package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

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
func (c ttyConfirmer) Confirm(ctx context.Context, prompt string) (bool, error) {
	tty, err := c.open()
	if err != nil {
		return false, nil
	}
	if !c.isTerminal(int(tty.Fd())) {
		_ = tty.Close()
		return false, nil
	}
	if _, err := fmt.Fprintf(tty, "%s [y/N] ", prompt); err != nil {
		_ = tty.Close()
		return false, nil
	}
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(tty).ReadString('\n')
		answer <- line
	}()
	select {
	case line := <-answer:
		_ = tty.Close()
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return true, nil
		}
		return false, nil
	case <-ctx.Done():
		_ = tty.Close() // ends the read
		return false, ctx.Err()
	}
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
