package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/king-ly01/lyonex/internal/model"
)

// Status values recorded in a WALEntry.
const (
	WALStatusRunning = "running"
	WALStatusOK      = "ok"
	WALStatusError   = "error"
)

// walSuffix turns a session id into its WAL file name: <id>.wal.jsonl.
const walSuffix = ".wal.jsonl"

// recoveryPrefix opens every synthesized tool result.
const recoveryPrefix = "Recovered from interrupted session: "

// walPreviewMaxRunes caps the args/output/error previews in the recovery summary.
const walPreviewMaxRunes = 160

// WALEntry is the durable record of one tool call, kept in <id>.wal.jsonl
// next to the session transcript. A running entry is written before the tool
// executes; the ok/error update replaces it in place and may omit ToolName
// and Args, which are then carried over from the running entry.
type WALEntry struct {
	ToolCallID string    `json:"tool_call_id"`
	ToolName   string    `json:"tool_name"`
	Args       string    `json:"args,omitempty"`
	Status     string    `json:"status"`
	Output     string    `json:"output,omitempty"`
	Error      string    `json:"error,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func (s *Store) walPath(id string) (string, error) {
	if err := validateID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, id+walSuffix), nil
}

// RecordWAL durably records entry in the session's WAL. Entries collapse by
// tool call ID in first-seen order: recording an existing ID replaces that
// line, keeping the ToolName and Args already stored when the new entry
// omits them. A zero UpdatedAt defaults to the current time in UTC.
func (s *Store) RecordWAL(id string, entry WALEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.walPath(id)
	if err != nil {
		return err
	}
	if strings.TrimSpace(entry.ToolCallID) == "" {
		return errors.New("wal entry requires a tool call id")
	}
	switch entry.Status {
	case WALStatusRunning, WALStatusOK, WALStatusError:
	default:
		return fmt.Errorf("invalid wal status %q", entry.Status)
	}
	if entry.UpdatedAt.IsZero() {
		entry.UpdatedAt = time.Now().UTC()
	}

	entries, _, err := readWALFile(p)
	if err != nil {
		return err
	}
	for i, prev := range entries {
		if prev.ToolCallID == entry.ToolCallID {
			entries[i] = mergeEntry(prev, entry)
			return writeWAL(p, entries)
		}
	}
	if strings.TrimSpace(entry.ToolName) == "" {
		return errors.New("wal entry requires a tool name")
	}
	return writeWAL(p, append(entries, entry))
}

func mergeEntry(prev, next WALEntry) WALEntry {
	if next.ToolName == "" {
		next.ToolName = prev.ToolName
	}
	if next.Args == "" {
		next.Args = prev.Args
	}
	return next
}

// ReadWAL returns the session's WAL entries collapsed by tool call ID in
// first-seen order. Blank, corrupt or truncated lines are ignored. A missing
// or empty WAL returns nil, nil.
func (s *Store) ReadWAL(id string) ([]WALEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.walPath(id)
	if err != nil {
		return nil, err
	}
	entries, _, err := readWALFile(p)
	return entries, err
}

// ClearWAL removes the session's WAL. A missing WAL is not an error.
func (s *Store) ClearWAL(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.walPath(id)
	if err != nil {
		return err
	}
	return removeWAL(p)
}

// RecoverWAL repairs unanswered calls without executing them again. It keeps
// the WAL until both the transcript and index have been persisted.
func (s *Store) RecoverWAL(id string) ([]model.Message, []WALEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wp, err := s.walPath(id)
	if err != nil {
		return nil, nil, err
	}
	entries, present, err := readWALFile(wp)
	if err != nil {
		return nil, nil, err
	}
	msgs, err := s.loadMessagesLocked(id)
	if !present {
		return msgs, nil, err
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if len(entries) == 0 {
		if err := removeWAL(wp); err != nil {
			return nil, nil, err
		}
		return msgs, nil, nil
	}

	msgs = repairMessages(msgs, entries)
	if err := s.replaceMessagesLocked(id, msgs); err != nil {
		return nil, nil, err
	}
	if err := removeWAL(wp); err != nil {
		return nil, nil, err
	}
	return msgs, entries, nil
}

// readWALFile reads a WAL file, skipping blank, corrupt, truncated or
// id-less lines and collapsing duplicates to the latest entry in first-seen
// order. present reports whether the file exists; a missing or empty WAL
// yields nil entries.
func readWALFile(path string) (entries []WALEntry, present bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	defer f.Close()

	// bufio.Reader has no line limit, so large tool outputs never fail the read.
	r := bufio.NewReader(f)
	for {
		line, rerr := r.ReadString('\n')
		if e, ok := parseWALLine(line); ok {
			entries = append(entries, e)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return nil, true, rerr
		}
	}
	return collapseWALEntries(entries), true, nil
}

func parseWALLine(line string) (WALEntry, bool) {
	var e WALEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &e); err != nil {
		return WALEntry{}, false
	}
	if strings.TrimSpace(e.ToolCallID) == "" {
		return WALEntry{}, false
	}
	return e, true
}

// collapseWALEntries keeps the latest entry per tool call ID at the position
// of its first appearance, carrying over name and args an update omits.
func collapseWALEntries(in []WALEntry) []WALEntry {
	var out []WALEntry
	pos := make(map[string]int, len(in))
	for _, e := range in {
		if j, ok := pos[e.ToolCallID]; ok {
			out[j] = mergeEntry(out[j], e)
			continue
		}
		pos[e.ToolCallID] = len(out)
		out = append(out, e)
	}
	return out
}

func writeWAL(path string, entries []WALEntry) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range entries {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	return writeFileAtomic(path, buf.Bytes())
}

func removeWAL(path string) error {
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	fsyncDir(filepath.Dir(path))
	return nil
}

// repairMessages returns msgs extended with a tool result for each unanswered
// tool call in the trailing turn (everything after the last user message) and
// one system summary of all entries. Calls that already have a tool result and
// an identical summary already present are skipped.
func repairMessages(msgs []model.Message, entries []WALEntry) []model.Message {
	byID := make(map[string]WALEntry, len(entries))
	for _, e := range entries {
		byID[e.ToolCallID] = e
	}
	start := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			start = i + 1
			break
		}
	}
	answered := make(map[string]bool)
	for _, m := range msgs[start:] {
		if m.Role == "tool" && m.ToolCallID != "" {
			answered[m.ToolCallID] = true
		}
	}

	out := make([]model.Message, 0, len(msgs)+len(entries)+1)
	out = append(out, msgs...)
	for _, m := range msgs[start:] {
		if m.Role != "assistant" {
			continue
		}
		for _, tc := range m.ToolCalls {
			if tc.ID == "" || answered[tc.ID] {
				continue
			}
			entry, recorded := byID[tc.ID]
			answered[tc.ID] = true
			name := tc.Function.Name
			if recorded && entry.ToolName != "" {
				name = entry.ToolName
			}
			out = append(out, model.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       name,
				Content:    repairContent(name, entry, recorded),
			})
		}
	}

	summary := recoverySummary(entries)
	if len(out) > 0 {
		if m := out[len(out)-1]; m.Role == "system" && m.Content == summary {
			return out
		}
	}
	return append(out, model.Message{Role: "system", Content: summary})
}

// repairContent is the tool result written for an unanswered call: name is
// the tool, entry the WAL record for it when one exists.
func repairContent(name string, entry WALEntry, recorded bool) string {
	subject := recoveryPrefix + "tool " + name
	if !recorded {
		return subject + " did not complete before session ended."
	}
	switch entry.Status {
	case WALStatusOK:
		if strings.TrimSpace(entry.Output) == "" {
			return subject + " completed before session ended (no output)."
		}
		return subject + " completed before session ended.\n\n" + entry.Output
	case WALStatusError:
		errText := entry.Error
		if strings.TrimSpace(errText) == "" {
			errText = "(no error details)"
		}
		output := entry.Output
		if strings.TrimSpace(output) == "" {
			output = "(no output)"
		}
		return subject + " failed before session ended.\n\nError: " + errText + "\n\nOutput: " + output
	default:
		return subject + " was running when session ended (possible partial side effects)."
	}
}

// recoverySummary renders the single system message describing every WAL
// entry: name, ID and status, plus single-line previews of args, error and
// output. It is deterministic for a given WAL so retries can detect it.
func recoverySummary(entries []WALEntry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Recovered from an interrupted session. %d tool call(s) were recorded before it ended:", len(entries))
	for _, e := range entries {
		b.WriteString("\n- ")
		b.WriteString(e.ToolName)
		b.WriteString(" (")
		b.WriteString(e.ToolCallID)
		b.WriteString(") ")
		b.WriteString(e.Status)
		if p := preview(e.Args); p != "" {
			b.WriteString("; args: " + p)
		}
		if p := preview(e.Error); p != "" {
			b.WriteString("; error: " + p)
		}
		if p := preview(e.Output); p != "" {
			b.WriteString("; output: " + p)
		}
	}
	return b.String()
}

// preview flattens s to one line and truncates it for the recovery summary.
func preview(s string) string {
	return truncateRunes(strings.Join(strings.Fields(s), " "), walPreviewMaxRunes)
}
