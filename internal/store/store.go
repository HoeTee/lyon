package store

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/king-ly01/lyonex/internal/config"
	"github.com/king-ly01/lyonex/internal/model"
)

type SessionMeta struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	WorkDir      string    `json:"work_dir"`
	Model        string    `json:"model"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	MessageCount int       `json:"message_count"`
}

type Store struct {
	dir string
	mu  sync.Mutex
}

// Open opens the session store under $XDG_DATA_HOME/lyonex/sessions.
func Open() (*Store, error) {
	dataDir, err := config.DataDir()
	if err != nil {
		return nil, err
	}
	return OpenDir(filepath.Join(dataDir, "sessions"))
}

// OpenDir opens a session store at a specific directory.
func OpenDir(dir string) (*Store, error) {
	if err := config.EnsureDir(dir); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// lockFileName is the flock target of a store directory. The file is never
// removed: unlinking a flock'd file lets two processes lock different inodes.
const lockFileName = ".lock"

func (s *Store) lockPath() string {
	return filepath.Join(s.dir, lockFileName)
}

// withFileLock runs fn while holding an exclusive advisory lock on the
// store's .lock file, so concurrent processes and goroutines serialize on
// every read and write of index.json, the transcripts and the WALs.
func (s *Store) withFileLock(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := config.EnsureDir(s.dir); err != nil {
		return err
	}
	f, err := os.OpenFile(s.lockPath(), os.O_CREATE|os.O_RDWR, config.FileMode)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

func newSessionID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

func (s *Store) indexPath() string {
	return filepath.Join(s.dir, "index.json")
}

// validateID rejects session ids that are empty or could escape the store
// directory (separators, backslashes and "..").
func validateID(id string) error {
	if id == "" || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return errors.New("invalid session id")
	}
	return nil
}

func (s *Store) sessionPath(id string) (string, error) {
	if err := validateID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, id+".jsonl"), nil
}

// writeFileAtomic durably replaces path with data: config.WriteFileSecure
// writes a 0600 temp file in the same directory, fsyncs and closes it, then
// renames it over path; the directory is then fsynced (best effort) so the
// rename survives a crash.
func writeFileAtomic(path string, data []byte) error {
	if err := config.WriteFileSecure(path, data); err != nil {
		return err
	}
	fsyncDir(filepath.Dir(path))
	return nil
}

// fsyncDir flushes directory entries of dir. Failures are ignored: callers
// only use it to make an already-atomic rename or removal durable.
func fsyncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

func (s *Store) loadIndexLocked() ([]SessionMeta, error) {
	data, err := os.ReadFile(s.indexPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []SessionMeta
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Store) saveIndexLocked(list []SessionMeta) error {
	sort.Slice(list, func(i, j int) bool {
		return list[i].UpdatedAt.After(list[j].UpdatedAt)
	})
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(s.indexPath(), data)
}

// Create creates a new session and adds it to index.json.
func (s *Store) Create(workDir, modelName, title string) (*SessionMeta, error) {
	var meta SessionMeta
	err := s.withFileLock(func() error {
		now := time.Now().UTC()
		meta = SessionMeta{
			ID:        newSessionID(),
			Title:     strings.TrimSpace(title),
			WorkDir:   workDir,
			Model:     modelName,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if meta.Title == "" {
			meta.Title = "New Session"
		}

		p, err := s.sessionPath(meta.ID)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(p, nil); err != nil {
			return err
		}

		list, err := s.loadIndexLocked()
		if err != nil {
			return err
		}
		list = append(list, meta)
		return s.saveIndexLocked(list)
	})
	if err != nil {
		return nil, err
	}
	return &meta, nil
}

// AppendMessage appends a message line to the session JSONL, fsyncs it and updates index metadata.
func (s *Store) AppendMessage(id string, msg model.Message) error {
	p, err := s.sessionPath(id)
	if err != nil {
		return err
	}
	line, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	return s.withFileLock(func() error {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, config.FileMode)
		if err != nil {
			return err
		}
		if _, err := f.Write(line); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}

		list, err := s.loadIndexLocked()
		if err != nil {
			return err
		}
		for i := range list {
			if list[i].ID == id {
				list[i].UpdatedAt = time.Now().UTC()
				list[i].MessageCount++
				if (list[i].Title == "" || list[i].Title == "New Session") && msg.Role == "user" && msg.Content != "" {
					list[i].Title = truncateRunes(msg.Content, 48)
				}
				break
			}
		}
		return s.saveIndexLocked(list)
	})
}

// ReplaceMessages atomically rewrites the session JSONL (used by /compact) and updates index metadata.
func (s *Store) ReplaceMessages(id string, msgs []model.Message) error {
	if _, err := s.sessionPath(id); err != nil {
		return err
	}
	return s.withFileLock(func() error {
		return s.replaceMessagesLocked(id, msgs)
	})
}

func (s *Store) replaceMessagesLocked(id string, msgs []model.Message) error {
	p, err := s.sessionPath(id)
	if err != nil {
		return err
	}
	// The index is read first so a broken one leaves the transcript untouched.
	list, err := s.loadIndexLocked()
	if err != nil {
		return err
	}
	var buf strings.Builder
	for _, m := range msgs {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := writeFileAtomic(p, []byte(buf.String())); err != nil {
		return err
	}

	now := time.Now().UTC()
	for i := range list {
		if list[i].ID == id {
			list[i].UpdatedAt = now
			list[i].MessageCount = len(msgs)
			return s.saveIndexLocked(list)
		}
	}
	list = append(list, SessionMeta{ID: id, Title: "New Session", CreatedAt: now, UpdatedAt: now, MessageCount: len(msgs)})
	return s.saveIndexLocked(list)
}

// UpdateModel records the model a session now runs on and refreshes UpdatedAt
// so a live switch shows in /sessions and survives a later resume. The
// transcript is untouched. A missing session returns os.ErrNotExist.
func (s *Store) UpdateModel(id, modelName string) error {
	if err := validateID(id); err != nil {
		return err
	}
	return s.withFileLock(func() error {
		list, err := s.loadIndexLocked()
		if err != nil {
			return err
		}
		for i := range list {
			if list[i].ID == id {
				list[i].Model = modelName
				list[i].UpdatedAt = time.Now().UTC()
				return s.saveIndexLocked(list)
			}
		}
		return os.ErrNotExist
	})
}

// LoadMessages reads all messages from a session JSONL file.
func (s *Store) LoadMessages(id string) ([]model.Message, error) {
	if _, err := s.sessionPath(id); err != nil {
		return nil, err
	}
	var msgs []model.Message
	err := s.withFileLock(func() error {
		var err error
		msgs, err = s.loadMessagesLocked(id)
		return err
	})
	return msgs, err
}

func (s *Store) loadMessagesLocked(id string) ([]model.Message, error) {
	p, err := s.sessionPath(id)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var msgs []model.Message
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var m model.Message
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		msgs = append(msgs, m)
	}
	return msgs, scanner.Err()
}

// List returns all sessions sorted by UpdatedAt descending.
func (s *Store) List() ([]SessionMeta, error) {
	var list []SessionMeta
	err := s.withFileLock(func() error {
		var err error
		list, err = s.listLocked()
		return err
	})
	return list, err
}

// listLocked loads and sorts the index; the caller holds the file lock.
func (s *Store) listLocked() ([]SessionMeta, error) {
	list, err := s.loadIndexLocked()
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].UpdatedAt.After(list[j].UpdatedAt)
	})
	return list, nil
}

// Get returns metadata for a single session by ID (or prefix match).
func (s *Store) Get(idOrPrefix string) (*SessionMeta, error) {
	var meta *SessionMeta
	err := s.withFileLock(func() error {
		list, err := s.listLocked()
		if err != nil {
			return err
		}
		for i := range list {
			if list[i].ID == idOrPrefix {
				meta = &list[i]
				return nil
			}
		}
		for i := range list {
			if strings.HasPrefix(list[i].ID, idOrPrefix) {
				meta = &list[i]
				return nil
			}
		}
		return os.ErrNotExist
	})
	if err != nil {
		return nil, err
	}
	return meta, nil
}

// truncateRunes collapses newlines and caps s at maxRunes runes, ending with an ellipsis when cut.
func truncateRunes(s string, maxRunes int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}
