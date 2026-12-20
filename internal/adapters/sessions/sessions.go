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
	idTimeLayout  = "20060102-150405"
	fileSuffix    = ".jsonl"
	maxRecordSize = 256 << 10
	lockAttempts  = 20
	lockDelay     = 25 * time.Millisecond
)

type lockBusyError struct{}

func (lockBusyError) Error() string { return "session lock busy" }

var errInvalidID = errors.New("invalid session ID")

// Store saves sessions in a caller-supplied directory.
type Store struct {
	dir string
	log zerowrap.Logger
}

var _ ports.SessionStore = (*Store)(nil)

// New creates the session directory if it does not exist.
func New(dir string, log zerowrap.Logger) (*Store, error) {
	if dir == "" {
		return nil, errors.New("empty session directory")
	}
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !ownedByUser(info) {
		return nil, errors.New("unsafe session directory")
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, err
		}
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
	// Read access lets Append check the final byte on the locked descriptor.
	const flags = os.O_APPEND | os.O_CREATE | os.O_RDWR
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
	file, err := s.openFile(id, flags)
	if err != nil {
		return nil, err
	}
	return &sessionLog{id: id, file: file}, nil
}

func ownedByUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

func privateRegularFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && ok && int(stat.Uid) == os.Getuid() && stat.Nlink == 1
}

func (s *Store) openFile(id string, flags int) (*os.File, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !privateRegularFile(info) {
		err = errors.New("unsafe session file")
	}
	if err == nil && info.Mode() != 0o600 {
		err = file.Chmod(0o600)
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func (s *Store) events(id string) ([]domain.SessionEvent, error) {
	var events []domain.SessionEvent
	err := s.scan(id, func(event domain.SessionEvent) { events = append(events, event) })
	return events, err
}

// scan retains at most one bounded record, draining oversized records in chunks.
func (s *Store) scan(id string, visit func(domain.SessionEvent)) (err error) {
	file, err := s.openFile(id, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	bad := 0
	defer func() {
		if bad != 0 {
			s.log.Warn().Str("component", "sessions").Str("id", id).Int("malformed_lines", bad).Msg("skipped malformed session lines")
		}
	}()
	reader := bufio.NewReader(file)
	var line []byte
	oversized := false
	for {
		chunk, err := reader.ReadSlice('\n')
		size := len(chunk)
		if size > 0 && chunk[size-1] == '\n' {
			size--
		}
		if !oversized {
			if len(line)+size > maxRecordSize {
				oversized = true
			} else {
				line = append(line, chunk[:size]...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && err != io.EOF {
			return err
		}
		if oversized {
			bad++
		} else if err == nil || len(line) > 0 {
			if event, ok := parseEvent(line); ok {
				visit(event)
			} else {
				bad++
			}
		}
		if err == io.EOF {
			return nil
		}
		line = line[:0]
		oversized = false
	}
}

func (s *Store) metadata(id string) (domain.SessionInfo, error) {
	info := domain.SessionInfo{ID: id}
	err := s.scan(id, func(event domain.SessionEvent) {
		if info.Started.IsZero() {
			info.Started = event.At
		}
		info.Last, info.Mode = event.At, event.Mode
		switch event.Type {
		case domain.SessionEventCommand:
			info.Commands++
		case domain.SessionEventTitle:
			info.Title = domain.SanitizeLine(event.Title, 60)
		}
	})
	return info, err
}

func parseEvent(line []byte) (domain.SessionEvent, bool) {
	var event domain.SessionEvent
	if err := json.Unmarshal(line, &event); err != nil || !validMetadata(event) {
		return event, false
	}
	switch event.Type {
	case domain.SessionEventCommand, domain.SessionEventTool, domain.SessionEventFinish, domain.SessionEventTitle, domain.SessionEventError:
		return event, true
	default:
		return event, false
	}
}

func validMetadata(event domain.SessionEvent) bool {
	return !event.At.IsZero() && (event.Mode == domain.ModeDesktop || event.Mode == domain.ModeHeadless)
}

func (s *Store) Recent(limit int) ([]domain.SessionInfo, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	var infos []domain.SessionInfo
	for _, id := range ids {
		info, err := s.metadata(id)
		if err != nil {
			return nil, err
		}
		if info.Last.IsZero() {
			continue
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
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !privateRegularFile(info) {
		return errors.New("unsafe session file")
	}
	return os.Remove(path)
}

// RemoveAll deletes regular session files, including logs with no valid events.
func (s *Store) RemoveAll() error {
	ids, err := s.ids()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.Remove(id); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Store) Prune(now time.Time, retention time.Duration) (int, error) {
	ids, err := s.ids()
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, id := range ids {
		info, err := s.metadata(id)
		if err != nil {
			return removed, err
		}
		last := info.Last
		if last.IsZero() {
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

func (l *sessionLog) Append(event domain.SessionEvent) (err error) {
	line, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if len(line) > maxRecordSize {
		return errors.New("session record too large")
	}
	line = append(line, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	fd := int(l.file.Fd())
	if err := lockExclusive(fd); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, flock(fd, syscall.LOCK_UN)) }()
	info, err := l.file.Stat()
	if err != nil {
		return err
	}
	if info.Size() > 0 {
		var tail [1]byte
		if _, err := l.file.ReadAt(tail[:], info.Size()-1); err != nil {
			return err
		}
		if tail[0] != '\n' {
			if _, err := l.file.Write([]byte{'\n'}); err != nil {
				return err
			}
		}
	}
	_, err = l.file.Write(line)
	return err
}

func lockExclusive(fd int) error {
	for i := range lockAttempts {
		err := flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err != syscall.EWOULDBLOCK {
			return err
		}
		if i+1 < lockAttempts {
			time.Sleep(lockDelay)
		}
	}
	return lockBusyError{}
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
