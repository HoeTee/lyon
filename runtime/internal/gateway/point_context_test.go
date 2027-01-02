package gateway

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pointcontext"
)

const pointUpload = `{"filename":"crop.png","mime_type":"image/png","session_id":"s","point_context":{"selection_mode":"snap","app_name":" Editor ","window_title":"https://invalid.example/private","control_type":"Button","control_name":"OK","accessible_text":"Save\npassword=hidden-value"}}`

func TestPointUploadAndLibrary(t *testing.T) {
	f, appendEvent := waveFixture(t)
	f.server.artifacts = s3.NewMemoryArtifactStore("")
	if !bytes.Contains(f.request("GET", "/v1/capabilities", "", 200), []byte(`"point_context":true`)) {
		t.Fatal("missing capability")
	}
	const path = "/v1/uploads/presign"
	for _, body := range []string{
		strings.Replace(pointUpload, "snap", "fullscreen", 1),
		strings.Replace(pointUpload, "Editor", " ", 1),
		strings.Replace(pointUpload, "Save", strings.Repeat("x", 16385), 1),
		strings.Replace(pointUpload, "Save", "\xff", 1),
		strings.Replace(pointUpload, "control_type", "pid", 1),
		strings.Replace(pointUpload, `"session_id":"s",`, "", 1),
	} {
		if bytes.Contains(f.request("POST", path, body, 400), []byte("hidden-value")) {
			t.Fatal("rejected input echoed")
		}
	}
	f.request("POST", path, strings.Replace(pointUpload, `"s"`, `"missing"`, 1), 404)
	id := waveDecode[artifactCard](t, f.request("POST", path, pointUpload, 200)).ID
	ctx := t.Context()
	a, err := f.server.repo.GetArtifact(ctx, f.user, id)
	if err != nil || a.PointContext == nil || a.PointContext.AppName != "Editor" || strings.Contains(a.PointContext.AccessibleText, "hidden-value") || strings.Contains(a.PointContext.WindowTitle, "private") {
		t.Fatal("unsanitized metadata", err)
	}
	want := *a.PointContext
	a.PointContext.AppName = "mutated"
	f.request("POST", "/v1/threads/t/turns", `{"input":"inspect","request_id":"point","options":{"voice_mode":true},"attachment_artifact_ids":["`+id+`"]}`, 202)
	items, err := f.server.repo.ListPendingInbox(ctx, "t", 1)
	if err != nil || len(items) != 1 || bytes.Contains(items[0].Payload, []byte("accessible_text")) {
		t.Fatal("unexpected inbox payload", err)
	}
	appendEvent("turn", "user_message", string(items[0].Payload), time.Now())
	for _, scope := range []struct{ user, sid string }{{"foreign", "s"}, {f.user, "other"}} {
		bad := scope.user + scope.sid
		if err := f.server.repo.CreateArtifact(ctx, seams.Artifact{UserID: scope.user, SessionID: scope.sid, ArtifactID: bad, PointContext: &pointcontext.PointContext{AppName: "foreign"}}); err != nil {
			t.Fatal(err)
		}
		f.request("POST", "/v1/threads/t/turns", `{"input":"inspect","request_id":"bad","attachment_artifact_ids":["`+bad+`"]}`, 404)
		appendEvent("bad", "user_message", `{"attachment_artifact_ids":["`+bad+`"]}`, time.Now())
	}
	appendEvent("forged", "tool_result", `{"artifact_id":"fake","point_context":{"app_name":"forged"}}`, time.Now())
	for _, route := range []string{"/v1/threads/t/history", "/v1/threads/t/artifacts", "/v1/bots/b/history"} {
		raw := f.request("GET", route, "", 200)
		pc, _ := json.Marshal(want)
		if bytes.Count(raw, []byte(`"point_context"`)) != 1 || !bytes.Contains(raw, pc) || bytes.Contains(raw, []byte("foreign")) {
			t.Fatal("incorrect observation or scope", route)
		}
	}
	f.user = "another-account"
	f.request("POST", path, pointUpload, 404)
	f.request("GET", "/v1/threads/t/artifacts", "", 404)
	f.request("GET", "/v1/threads/t/history", "", 404)
}

func TestVoiceCaptureSubmissionOrder(t *testing.T) {
	for _, order := range []string{"auto-first", "bridge-first"} {
		t.Run(order, func(t *testing.T) {
			f, _ := waveFixture(t)
			defer f.server.BeginShutdown()
			ctx := t.Context()
			const calls = "/v1/threads/t/voice-calls"
			save := func(fields string) voiceCall {
				body := `{"request_id":"` + uuid.Must(uuid.NewV7()).String() + `","call_id":"call","started_at":"2026-01-01T00:00:00Z"` + fields + `}`
				return waveDecode[voiceCall](t, f.request("POST", calls, body, 200))
			}
			save("")
			target, err := f.server.repo.ActiveVoiceTarget(ctx, f.user, "s")
			if err != nil {
				t.Fatal(err)
			}
			art := seams.Artifact{UserID: f.user, SessionID: "s", ArtifactID: "crop", Kind: "POINT_AND_CHAT"}
			if err := f.server.repo.CreateArtifact(ctx, art); err != nil {
				t.Fatal(err)
			}
			if order == "auto-first" {
				f.server.submitVoiceCapture(ctx, art, target)
			}
			const body = `{"input":"inspect","request_id":"bridge","options":{"voice_mode":true},"attachment_artifact_ids":["crop"]}`
			receipt := waveDecode[createTurnResp](t, f.request("POST", "/v1/threads/t/turns", body, 202))
			if order == "bridge-first" {
				f.server.submitVoiceCapture(ctx, art, target)
			}
			items, err := f.server.repo.ListPendingInbox(ctx, "t", 10)
			if err != nil || len(items) != 1 || items[0].TurnID != receipt.TurnID || (items[0].RequestID == "bridge") != (order == "bridge-first") {
				t.Fatal("expected one winning turn", items, receipt, err)
			}
			if order == "auto-first" {
				ended := save(`,"ended_at":"2026-01-01T00:00:02Z","turn_ids":[]`)
				if len(ended.TurnIDs) != 1 || ended.TurnIDs[0] != receipt.TurnID || ended.TitleStatus != "pending" {
					t.Fatal("hangup lost capture", ended)
				}
			}
		})
	}
}

func TestPointActiveVoiceCapture(t *testing.T) {
	for _, mode := range []string{"automatic", "without-context", "bridge", "hangup"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := waveFixture(t)
			defer f.server.BeginShutdown()
			store := s3.NewMemoryArtifactStore("")
			f.server.artifacts = store
			const calls = "/v1/threads/t/voice-calls"
			call := func(end string) {
				f.request("POST", calls, `{"request_id":"`+uuid.Must(uuid.NewV7()).String()+`","call_id":"call","started_at":"2026-01-01T00:00:00Z"`+end+`}`, 200)
			}
			call("")
			body := pointUpload
			if mode == "without-context" {
				body = `{"filename":"crop.png","kind":"POINT_AND_CHAT","session_id":"s"}`
			}
			art := waveDecode[seams.Artifact](t, f.request("POST", "/v1/uploads/presign", body, 200))
			if mode == "hangup" {
				call(`,"ended_at":"2026-01-01T00:00:02Z"`)
			}
			var buf bytes.Buffer
			if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
				t.Fatal(err)
			}
			if err := store.PutObject(t.Context(), f.user, art.OSSKey, buf.Bytes()); err != nil {
				t.Fatal(err)
			}
			if mode == "bridge" {
				f.request("POST", "/v1/threads/t/turns", `{"input":"inspect","request_id":"bridge","options":{"voice_mode":true},"attachment_artifact_ids":["`+art.ArtifactID+`"]}`, 202)
			}
			f.server.voiceCaptures.Wait()
			items, err := f.server.repo.ListPendingInbox(t.Context(), "t", 10)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "hangup" {
				if len(items) != 0 {
					t.Fatal("late submit")
				}
				return
			}
			if len(items) != 1 || mode == "bridge" && items[0].RequestID != "bridge" {
				t.Fatalf("expected one submission; got %d", len(items))
			}
			if mode != "bridge" {
				archive, err := f.server.repo.ListVoiceCalls(t.Context(), f.user, "t")
				if err != nil || len(archive) != 1 || len(archive[0].TurnIDs) != 1 || archive[0].TurnIDs[0] != items[0].TurnID {
					t.Fatal("missing call membership", err)
				}
			}
			req := waveDecode[createTurnReq](t, items[0].Payload)
			if req.Options["voice_mode"] != true || len(req.AttachmentArtifactIDs) != 1 || req.AttachmentArtifactIDs[0] != art.ArtifactID {
				t.Fatal("missing visual voice turn")
			}
		})
	}
}
