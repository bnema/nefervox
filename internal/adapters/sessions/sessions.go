// Package sessions stores command sessions as private JSON Lines files.
package sessions

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/nefervox/internal/ports"
	"bnema.dev/zerowrap"
)

const (
	idTimeLayout = "20060102-150405"
	fileSuffix   = ".jsonl"
)

var errInvalidID = errors.New("invalid session ID")

// Store saves sessions in a caller-supplied directory.
type Store struct {
	dir string
	log zerowrap.Logger
}

var _ ports.SessionStore = (*Store)(nil)

// New creates the session directory if it does not exist.
func New(dir string, log zerowrap.Logger) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir, log: log}, nil
}

func (s *Store) path(id string) (string, error) {
	if !domain.ValidSessionID(id) {
		return "", errInvalidID
	}
	return filepath.Join(s.dir, id+fileSuffix), nil
}

// ids returns regular session files in ascending ID order (ReadDir sorts by name).
func (s *Store) ids() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), fileSuffix)
		if ok && entry.Type().IsRegular() && domain.ValidSessionID(id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (s *Store) Open(now time.Time, mode domain.CommandMode, gap time.Duration) (ports.SessionLog, []domain.SessionEvent, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, nil, err
	}
	const flags = os.O_APPEND | os.O_CREATE | os.O_WRONLY
	if len(ids) != 0 {
		id := ids[len(ids)-1]
		events, err := s.events(id)
		if err != nil {
			return nil, nil, err
		}
		if len(events) != 0 {
			last := events[len(events)-1]
			if last.Mode == mode && now.Sub(last.At) <= gap {
				l, err := s.openLog(id, flags)
				if err != nil {
					return nil, nil, err
				}
				return l, events, nil
			}
		}
	}

	// Exclusive creation prevents a random suffix collision from merging logs.
	for {
		var suffix [3]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return nil, nil, err
		}
		id := now.Local().Format(idTimeLayout) + "-" + hex.EncodeToString(suffix[:])
		l, err := s.openLog(id, flags|os.O_EXCL)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		return l, nil, nil
	}
}

func (s *Store) openLog(id string, flags int) (*sessionLog, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	return &sessionLog{id: id, file: file}, nil
}

func (s *Store) events(id string) ([]domain.SessionEvent, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("session is not a regular file")
	}

	var events []domain.SessionEvent
	bad := 0
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) != 0 {
			event, ok := parseEvent(line)
			if ok {
				events = append(events, event)
			} else {
				bad++
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if bad != 0 {
		s.log.Warn().Str("component", "sessions").Str("id", id).Int("malformed_lines", bad).Msg("skipped malformed session lines")
	}
	return events, nil
}

func parseEvent(line []byte) (domain.SessionEvent, bool) {
	var event domain.SessionEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return event, false
	}
	switch event.Type {
	case domain.SessionEventCommand, domain.SessionEventTool, domain.SessionEventFinish, domain.SessionEventTitle, domain.SessionEventError:
		return event, true
	default:
		return event, false
	}
}

func (s *Store) Recent(limit int) ([]domain.SessionInfo, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	var infos []domain.SessionInfo
	for _, id := range ids {
		events, err := s.events(id)
		if err != nil {
			return nil, err
		}
		if len(events) == 0 {
			continue
		}
		last := events[len(events)-1]
		info := domain.SessionInfo{ID: id, Mode: last.Mode, Started: events[0].At, Last: last.At}
		for _, event := range events {
			switch event.Type {
			case domain.SessionEventCommand:
				info.Commands++
			case domain.SessionEventTitle:
				info.Title = domain.SanitizeLine(event.Title, 60)
			}
		}
		infos = append(infos, info)
	}
	sort.Slice(infos, func(i, j int) bool {
		if infos[i].Last.Equal(infos[j].Last) {
			return infos[i].ID > infos[j].ID
		}
		return infos[i].Last.After(infos[j].Last)
	})
	if limit > 0 && len(infos) > limit {
		infos = infos[:limit]
	}
	return infos, nil
}

func (s *Store) Read(id string, maxRunes int) (string, error) {
	events, err := s.events(id)
	if err != nil {
		return "", err
	}
	return domain.RenderSessionContext(events, maxRunes), nil
}

func (s *Store) Remove(id string) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

func (s *Store) Prune(now time.Time, retention time.Duration) (int, error) {
	ids, err := s.ids()
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, id := range ids {
		events, err := s.events(id)
		if err != nil {
			return removed, err
		}
		var last time.Time
		if len(events) != 0 {
			last = events[len(events)-1].At
		} else {
			last, err = time.ParseInLocation(idTimeLayout, id[:len(idTimeLayout)], time.Local)
			if err != nil {
				continue
			}
		}
		if now.Sub(last) > retention {
			if err := s.Remove(id); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}

type sessionLog struct {
	id   string
	file *os.File
	mu   sync.Mutex // Flock does not serialize users of the same open file description.
}

var _ ports.SessionLog = (*sessionLog)(nil)

func (l *sessionLog) ID() string { return l.id }

func (l *sessionLog) Append(event domain.SessionEvent) error {
	line, err := json.Marshal(event)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	fd := int(l.file.Fd())
	if err := flock(fd, syscall.LOCK_EX); err != nil {
		return err
	}
	_, err = l.file.Write(line)
	return errors.Join(err, flock(fd, syscall.LOCK_UN))
}

func (l *sessionLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.file.Close()
}

func flock(fd, how int) error {
	for {
		err := syscall.Flock(fd, how)
		if err != syscall.EINTR {
			return err
		}
	}
}
