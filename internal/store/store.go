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

func newSessionID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

func (s *Store) indexPath() string {
	return filepath.Join(s.dir, "index.json")
}

func (s *Store) sessionPath(id string) (string, error) {
	if id == "" || strings.Contains(id, "/") || strings.Contains(id, "..") {
		return "", errors.New("invalid session id")
	}
	return filepath.Join(s.dir, id+".jsonl"), nil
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
	return config.WriteFileSecure(s.indexPath(), data)
}

// Create creates a new session and adds it to index.json.
func (s *Store) Create(workDir, modelName, title string) (*SessionMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	meta := SessionMeta{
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
		return nil, err
	}
	if err := config.WriteFileSecure(p, nil); err != nil {
		return nil, err
	}

	list, err := s.loadIndexLocked()
	if err != nil {
		return nil, err
	}
	list = append(list, meta)
	if err := s.saveIndexLocked(list); err != nil {
		return nil, err
	}
	return &meta, nil
}

// AppendMessage appends a message line to the session JSONL and updates index metadata.
func (s *Store) AppendMessage(id string, msg model.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, err := s.sessionPath(id)
	if err != nil {
		return err
	}
	line, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, config.FileMode)
	if err != nil {
		return err
	}
	_, werr := f.Write(line)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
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
				list[i].Title = truncateTitle(msg.Content, 48)
			}
			break
		}
	}
	return s.saveIndexLocked(list)
}

// ReplaceMessages atomically rewrites the session JSONL (used by /compact).
func (s *Store) ReplaceMessages(id string, msgs []model.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, err := s.sessionPath(id)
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
	if err := config.WriteFileSecure(p, []byte(buf.String())); err != nil {
		return err
	}

	list, err := s.loadIndexLocked()
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].ID == id {
			list[i].UpdatedAt = time.Now().UTC()
			list[i].MessageCount = len(msgs)
			break
		}
	}
	return s.saveIndexLocked(list)
}

// LoadMessages reads all messages from a session JSONL file.
func (s *Store) LoadMessages(id string) ([]model.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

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
	s.mu.Lock()
	defer s.mu.Unlock()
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
	list, err := s.List()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == idOrPrefix {
			return &list[i], nil
		}
	}
	for i := range list {
		if strings.HasPrefix(list[i].ID, idOrPrefix) {
			return &list[i], nil
		}
	}
	return nil, os.ErrNotExist
}

func truncateTitle(s string, maxRunes int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}
