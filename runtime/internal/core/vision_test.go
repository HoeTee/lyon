package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (e *testEnv) visionUpload(t *testing.T, id, owner, session, mime string, data []byte) {
	t.Helper()
	key := "users/" + owner + "/uploads/" + id + "/private.png"
	if err := putArtifactObject(t.Context(), e.brain.Artifacts, owner, key, data, mime); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.CreateArtifact(t.Context(), seams.Artifact{UserID: owner, SessionID: session, ArtifactID: id, OSSKey: key, Filename: "private.png", MimeType: mime, SizeBytes: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) visionPrompt(t *testing.T, turn string, ids ...string) []seams.ChatMessage {
	t.Helper()
	e.historyEvent(t, e.threadID, turn, "user_message", ThreadEventPayload{Content: turn, AttachmentArtifactIDs: ids})
	th, err := e.repo.GetThread(t.Context(), e.threadID)
	if err != nil {
		t.Fatal(err)
	}
	req, _, err := e.brain.buildContextAndCompactForTurn(t.Context(), nil, seams.LeasedThread{UserID: e.userID, ThreadID: e.threadID}, th, nil, turn, false)
	if err != nil {
		t.Fatal(err)
	}
	return req.Messages[1:]
}

func visionPNG(t *testing.T, shade byte) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	img.SetGray(0, 0, color.Gray{Y: shade})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestVisionComparison(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.brain.Artifacts = s3.NewMemoryArtifactStore("http://mem")
	var want []string
	for i, id := range []string{"projectA", "projectB"} {
		data := visionPNG(t, byte(i))
		e.visionUpload(t, id, e.userID, e.sessionID, "image/png", data)
		want = append(want, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(data))
		e.model.OnCall(func(_ context.Context, r seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			var got []string
			for _, m := range r.Messages {
				if m.Role == "user" && len(m.ImageDataURLs) == 1 {
					got = append(got, m.ImageDataURLs[0])
				}
			}
			if !slices.Equal(got, want[:i+1]) {
				t.Errorf("turn %d: got %v", i, got)
			}
			return &seams.ModelResp{Text: "observed"}, nil
		})
	}
	if err := e.brain.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer e.brain.Shutdown(context.Background())
	for i, id := range []string{"projectA", "projectB"} {
		payload, _ := json.Marshal(ThreadEventPayload{Content: id, AttachmentArtifactIDs: []string{id}})
		_, _, err := e.repo.EnqueueControl(t.Context(), seams.ControlInboxItem{UserID: e.userID, ThreadID: e.threadID, RequestID: id, Kind: "SUBMIT", SenderKind: "HUMAN", SenderID: e.userID, Payload: payload, Status: "PENDING", CreatedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 3*time.Second, id, func() bool {
			events, _ := e.repo.ListThreadEvents(t.Context(), e.threadID, 0, true, 100)
			n := 0
			for _, ev := range events {
				if ev.Kind == "turn.succeeded" {
					n++
				}
			}
			return n == i+1
		})
	}
}

type foreignEventRepo struct{ seams.Repository }

func (r foreignEventRepo) ListThreadEvents(ctx context.Context, id string, after int64, committed bool, limit int) ([]seams.ThreadEvent, error) {
	events, err := r.Repository.ListThreadEvents(ctx, id, after, committed, limit)
	for i := range events {
		events[i].ThreadID = "different-thread"
	}
	return events, err
}

func TestVisionRejectsForeignThreadEvent(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.brain.Artifacts = s3.NewMemoryArtifactStore("http://mem")
	e.visionUpload(t, "private", e.userID, e.sessionID, "image/png", visionPNG(t, 0))
	e.brain.Repo = foreignEventRepo{e.repo}
	m := e.visionPrompt(t, "scope", "private")[0]
	if len(m.ImageDataURLs) != 0 || strings.Contains(m.Content, "private.png") {
		t.Fatal("foreign thread attachment disclosed")
	}
}

func TestVisionIsolationAndFallback(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.brain.Artifacts = s3.NewMemoryArtifactStore("http://mem")
	data := visionPNG(t, 0)
	e.visionUpload(t, "foreign", "other", "", "image/png", data)
	e.visionUpload(t, "unrelated", e.userID, "other-session", "image/png", data)
	m := e.visionPrompt(t, "scope", "foreign", "unrelated", "missing")[0]
	if len(m.ImageDataURLs) != 0 || strings.Contains(m.Content, "private.png") || !strings.Contains(m.Content, "missing") {
		t.Fatal(m.Content)
	}
	e.visionUpload(t, "spoof", e.userID, "", "image/png", []byte("not a png"))
	e.visionUpload(t, "text", e.userID, "", "text/plain", data)
	e.visionUpload(t, "mismatch", e.userID, "", "image/jpeg", data)
	m = e.visionPrompt(t, "files", "spoof", "text", "mismatch")[1]
	if len(m.ImageDataURLs) != 0 || strings.Count(m.Content, "artifact_id=") != 3 {
		t.Fatal(m.Content)
	}
	e.visionUpload(t, "offline", e.userID, "", "image/png", data)
	e.brain.Artifacts = nil
	m = e.visionPrompt(t, "fallback", "offline")[2]
	if len(m.ImageDataURLs) != 0 || !strings.Contains(m.Content, "offline") {
		t.Fatal(m.Content)
	}
}

func TestVisionNewestFirst(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.brain.Artifacts = s3.NewMemoryArtifactStore("http://mem")
	var urls []string
	ids := strings.Fields("a b c d e f g h i")
	for i, id := range ids {
		data := visionPNG(t, byte(i))
		e.visionUpload(t, id, e.userID, "", "", data)
		urls = append(urls, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(data))
	}
	e.visionPrompt(t, "old", ids[:4]...)
	msgs := e.visionPrompt(t, "new", ids[4:]...)
	if !slices.Equal(msgs[0].ImageDataURLs, urls[:2]) || !slices.Equal(msgs[1].ImageDataURLs, urls[4:8]) || strings.Count(msgs[0].Content, "artifact_id=") != 2 || strings.Count(msgs[1].Content, "artifact_id=") != 1 {
		t.Fatal("wrong image order, counts or fallback notes")
	}
}

func TestVisionBytes(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.brain.Artifacts = s3.NewMemoryArtifactStore("http://mem")
	data := make([]byte, 4<<20+1)
	copy(data, visionPNG(t, 0))
	e.visionUpload(t, "large", e.userID, "", "image/png", data)
	e.visionUpload(t, "fits", e.userID, "", "image/png", data[:4<<20])
	m := e.visionPrompt(t, "sizes", "large", "fits", "fits", "fits", "fits")[0]
	if len(m.ImageDataURLs) != 3 || !strings.Contains(m.Content, "large") || strings.Count(m.Content, "artifact_id=") != 2 {
		t.Fatalf("got %d images: %s", len(m.ImageDataURLs), m.Content)
	}
}
