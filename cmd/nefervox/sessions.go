package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"bnema.dev/nefervox/internal/adapters/modestate"
	"bnema.dev/nefervox/internal/adapters/sessions"
	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/zerowrap"
	"golang.org/x/term"
)

var errSessionsUsage = errors.New("usage: nefervox sessions [show ID|rm ID|rm --all [--yes]]")

func runSessions(log zerowrap.Logger, retention time.Duration, args []string, in *os.File, out, prompt io.Writer) error {
	switch {
	case len(args) == 0:
	case len(args) == 1 && (args[0] == "--help" || args[0] == "-h"):
		_, err := fmt.Fprintln(out, errSessionsUsage)
		return err
	case len(args) == 2 && (args[0] == "show" || args[0] == "rm"):
		if args[0] != "rm" || args[1] != "--all" {
			if !domain.ValidSessionID(args[1]) {
				return errors.New("invalid session ID")
			}
		} else {
			if !term.IsTerminal(int(in.Fd())) {
				return errors.New("sessions rm --all requires a terminal or --yes")
			}
			if _, err := fmt.Fprint(prompt, "Remove all saved sessions? [y/N] "); err != nil {
				return err
			}
			line, err := bufio.NewReader(in).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			switch strings.ToLower(strings.TrimSpace(line)) {
			case "y", "yes":
			default:
				return nil
			}
		}
	case len(args) == 3 && args[0] == "rm" && args[1] == "--all" && args[2] == "--yes":
	default:
		return errSessionsUsage
	}
	modePath, err := modestate.DefaultPath()
	if err != nil {
		return err
	}
	store, err := sessions.New(filepath.Join(filepath.Dir(modePath), "sessions"), log)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		if _, err := store.Prune(time.Now(), retention); err != nil {
			return err
		}
		rows, err := store.Recent(20)
		if err != nil {
			return err
		}
		for _, row := range rows {
			title := domain.SanitizeLine(strings.ReplaceAll(row.Title, "|", "｜"), 60)
			if _, err := fmt.Fprintf(out, "%s | %s | %s | %s\n", row.ID, row.Last.Local().Format("2006-01-02 15:04"), row.Mode, title); err != nil {
				return err
			}
		}
		return nil
	}
	if args[0] == "show" {
		text, err := store.Read(args[1], 0)
		if err != nil || text == "" {
			return err
		}
		_, err = fmt.Fprintln(out, text)
		return err
	}
	if args[1] == "--all" {
		return store.RemoveAll()
	}
	return store.Remove(args[1])
}
