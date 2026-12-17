package sharing

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/king-ly01/lyonex/internal/config"
)

type Descriptor struct {
	SessionID string    `json:"session_id"`
	PID       int       `json:"pid"`
	Addr      string    `json:"addr"`
	Token     string    `json:"token"`
	StartedAt time.Time `json:"started_at"`
}

func RuntimeDir() (string, error) {
	data, err := config.DataDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(data, "runtime", "sessions")
	return dir, config.EnsureDir(dir)
}

func validateSessionID(id string) error {
	if id == "" || strings.IndexFunc(id, unicode.IsSpace) >= 0 || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return errors.New("invalid session ID")
	}
	return nil
}

func WithSessionLock(sessionID string, fn func(dir string) error) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	dir, err := RuntimeDir()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, sessionID+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	fd := int(f.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	return fn(dir)
}

func SaveDescriptorLocked(dir string, desc Descriptor) error {
	if err := validateSessionID(desc.SessionID); err != nil {
		return err
	}
	data, err := json.Marshal(desc)
	if err != nil {
		return err
	}
	return config.WriteFileSecure(filepath.Join(dir, desc.SessionID+".json"), data)
}

func LoadDescriptorLocked(dir, sessionID string) (Descriptor, error) {
	var d Descriptor
	if err := validateSessionID(sessionID); err != nil {
		return d, err
	}
	data, err := os.ReadFile(filepath.Join(dir, sessionID+".json"))
	if err != nil {
		return d, err
	}
	err = json.Unmarshal(data, &d)
	return d, err
}

func LoadDescriptor(sessionID string) (Descriptor, error) {
	var d Descriptor
	err := WithSessionLock(sessionID, func(dir string) error {
		var err error
		d, err = LoadDescriptorLocked(dir, sessionID)
		return err
	})
	return d, err
}

func RemoveDescriptorIfMatchLocked(dir, sessionID, token string) error {
	d, err := LoadDescriptorLocked(dir, sessionID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || d.Token != token {
		return err
	}
	err = os.Remove(filepath.Join(dir, sessionID+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func ProbeDescriptor(ctx context.Context, desc Descriptor) (*StateSnapshot, bool) {
	snap, err := (&AttachClient{desc: desc}).State(ctx)
	if err != nil || snap.SessionID != desc.SessionID {
		return nil, false
	}
	return snap, true
}
