package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type voiceModelStub struct {
	seams.ModelProvider
	started chan struct{}
	release chan struct{}
}

func (m voiceModelStub) StreamChat(ctx context.Context, req seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	if strings.Contains(req.Messages[1].Content, "updated summary") {
		return nil, errors.New("model unavailable")
	}
	close(m.started)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.release:
		return &seams.ModelResp{Text: "Planning our next team meeting"}, nil
	}
}

func voiceBody(fields string) string {
	return `{"request_id":"` + uuid.Must(uuid.NewV7()).String() + `",` + fields + `}`
}

const voicePath = "/v1/threads/t/voice-calls"
const voiceBase = `"call_id":"c","started_at":"2026-01-01T00:00:00Z"`

func TestVoiceReceiptWindow(t *testing.T) {
	f, _ := waveFixture(t)
	text := strings.Repeat("transcript", 1024)
	first := voiceBody(voiceBase + `,"utterances":[{"role":"user","text":"` + text + `"}]`)
	f.request("POST", voicePath, first, 200)
	patch := voiceBody(`"feedback":"up"`)
	receipt := f.request("PATCH", voicePath+"/c", patch, 200)
	for range 63 {
		f.request("PATCH", voicePath+"/c", voiceBody(`"feedback":"down"`), 200)
	}
	state, err := f.server.repo.LoadVoiceArchive(t.Context(), f.user, "t")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Receipts) != 64 || bytes.Count(data, []byte(text)) != 1 {
		t.Fatalf("receipts=%d transcript copies=%d", len(state.Receipts), bytes.Count(data, []byte(text)))
	}
	if !bytes.Equal(receipt, f.request("PATCH", voicePath+"/c", patch, 200)) {
		t.Fatal("oldest retained receipt changed")
	}
	if c := waveDecode[voiceCall](t, f.request("POST", voicePath, first, 200)); c.Revision != 66 {
		t.Fatal("first receipt not evicted")
	}
}

func TestVoiceArrayPresenceConflict(t *testing.T) {
	for _, field := range []string{"utterances", "job_turn_ids"} {
		t.Run(field, func(t *testing.T) {
			f, _ := waveFixture(t)
			body := voiceBody(voiceBase)
			f.request("POST", voicePath, body, 200)
			f.request("POST", voicePath, strings.TrimSuffix(body, "}")+`,"`+field+`":[]}`, 409)
		})
	}
}

type voiceTitleResult struct {
	seams.ModelProvider
	text string
	err  error
}

func (m voiceTitleResult) StreamChat(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	return &seams.ModelResp{Text: m.text}, m.err
}

func TestVoiceTitleModelOutput(t *testing.T) {
	s := &PublicServer{voiceTitleSlots: make(chan struct{}, 1)}
	call := voiceCall{Summary: "user: 请帮我查一下 assistant: 好的"}
	for _, tc := range []struct{ response, want string }{
		{"查询 Lauren Tan 近24小时推文", "查询 Lauren Tan 近24小时推文"},
		{"查询天气", "查询天气"},
		{" \n 「《天气》」 \r\nextra text", "天气"},
		{"あしたのてんき", "请帮我查一下"},
		{"날씨", "请帮我查一下"},
		{"'Weather forecast'", "请帮我查一下"},
		{"user: 查询天气 assistant: 好的", "请帮我查一下"},
		{strings.Repeat("天", 37), "请帮我查一下"},
	} {
		s.models = voiceTitleResult{text: tc.response}
		if got := s.generateVoiceTitle(t.Context(), "u", call, 0); got != tc.want {
			t.Errorf("response %q: got %q, want %q", tc.response, got, tc.want)
		}
	}
}

func TestVoiceTitleTranscriptLanguage(t *testing.T) {
	for _, tc := range []struct{ transcript, response, want string }{
		{"嗯，好的", "A Brief Verbal Acknowledgment", "嗯，好的"},
		{"北京今天会不会下雨", "北京天气", "北京天气"},
		{"查一下 GitHub Copilot", "代码助手查询", "代码助手查询"},
		{"查查 GitHub Copilot", "代码助手查询", "代码助手查询"},
		{"查 GitHub Copilot", "代码助手查询", "代码助手查询"},
		{"東京にいきたい", "とうきょうへのたび", "とうきょうへのたび"},
		{"東京ホテル", "ホテルのよやく", "ホテルのよやく"},
		{"Will it rain today?", "北京天气A", "Will it rain today?"},
		{"Will it rain today?", "'Weather forecast'", "Weather forecast"},
		{"Will it rain today?", "北京天气", "Will it rain today?"},
		{"あしたのてんき", "あしたのてんき", "あしたのてんき"},
		{"날씨", "날씨", "날씨"},
	} {
		s := &PublicServer{voiceTitleSlots: make(chan struct{}, 1), models: voiceTitleResult{text: tc.response}}
		call := voiceCall{Summary: "Call summary", Utterances: []voiceUtterance{{Role: "user", Text: tc.transcript}}}
		if got := s.generateVoiceTitle(t.Context(), "u", call, 0); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.transcript, got, tc.want)
		}
	}
}

func TestVoiceTitleModelFailure(t *testing.T) {
	s := &PublicServer{voiceTitleSlots: make(chan struct{}, 1), models: voiceTitleResult{err: errors.New("offline")}}
	call := voiceCall{Summary: "user: 查询  最近\n推文 assistant: 好的"}
	if got := s.generateVoiceTitle(t.Context(), "u", call, 0); got != "查询 最近 推文" {
		t.Errorf("summary fallback: %q", got)
	}
	call.Utterances = []voiceUtterance{
		{Role: "assistant", Text: "你好"}, {Role: "user", Text: "  "},
		{Role: "user", Text: "user: " + strings.Repeat("界", 40)},
	}
	if got := s.generateVoiceTitle(t.Context(), "u", call, 0); got != strings.Repeat("界", 31)+"…" {
		t.Errorf("utterance fallback: %q", got)
	}
}

func TestVoiceTitleLaterPage(t *testing.T) {
	f, appendEvent := waveFixture(t)
	if err := f.server.repo.CreateTurn(t.Context(), nil, seams.Turn{ThreadID: "t", TurnID: "late", UserID: f.user, Status: "SUCCEEDED"}); err != nil {
		t.Fatal(err)
	}
	for range 1000 {
		appendEvent("other", "user_message", `{"content":"unrelated"}`, time.Now())
	}
	appendEvent("late", "user_message", `{"content":"Planning the next team meeting"}`, time.Now())
	f.request("POST", voicePath, voiceBody(voiceBase+`,"ended_at":"2026-01-01T00:01:00Z","turn_ids":["late"]`), 200)
	f.server.voiceTitles.Wait()
	if c := waveDecode[voiceCallState](t, f.request("GET", voicePath, "", 200)).Calls[0]; c.Title != "Planning the next team meeting" {
		t.Fatal(c.Title)
	}
}

func TestVoiceTitleShutdownAndRestart(t *testing.T) {
	f, _ := waveFixture(t)
	m := voiceModelStub{started: make(chan struct{}), release: make(chan struct{})}
	f.server.models = m
	defer func() { close(m.release); f.server.voiceTitles.Wait() }()
	f.request("POST", voicePath, voiceBody(voiceBase+`,"ended_at":"2026-01-01T00:01:00Z","summary":"Restart the interrupted title job"`), 200)
	select {
	case <-m.started:
	case <-time.After(time.Second):
		t.Fatal("worker never started")
	}
	f.request("GET", voicePath, "", 200)
	f.server.BeginShutdown()
	if len(f.server.voiceTitleSlots) != 0 {
		t.Fatal("shutdown left model running")
	}
	restarted := NewPublicServer(PublicConfig{Auth: speechTestAuth{}, Repo: f.server.repo})
	f.handler = restarted.Handler()
	f.request("GET", voicePath, "", 200)
	restarted.voiceTitles.Wait()
	if c := waveDecode[voiceCallState](t, f.request("GET", voicePath, "", 200)).Calls[0]; c.TitleStatus != "ready" || c.Title != "Restart the interrupted title j…" {
		t.Fatal(c.TitleStatus, c.Title)
	}
}

type titleFailureRepo struct{ seams.Repository }

func (r titleFailureRepo) SaveVoiceCall(ctx context.Context, user string, c seams.VoiceCall, rev int, id, digest string) (*seams.VoiceCall, error) {
	if c.TitleStatus == "ready" {
		return nil, errors.New("write failed")
	}
	return r.Repository.SaveVoiceCall(ctx, user, c, rev, id, digest)
}
func TestVoiceTitleSaveFailure(t *testing.T) {
	f, _ := waveFixture(t)
	f.server.repo = titleFailureRepo{f.server.repo}
	f.request("POST", voicePath, voiceBody(voiceBase+`,"summary":"A generated call title","ended_at":"2026-01-01T00:01:00Z"`), 200)
	f.server.voiceTitles.Wait()
	calls, err := f.server.repo.ListVoiceCalls(t.Context(), f.user, "t")
	if err != nil || len(calls) != 1 {
		t.Fatal(err, calls)
	}
	if c := calls[0]; c.TitleStatus != "failed" || c.Title != "" || c.Revision != 2 {
		t.Fatal(c)
	}
}

func TestVoiceArchiveV2(t *testing.T) {
	for _, tc := range []struct {
		name, patch, title string
		revision           int
	}{
		{"feedback", "", "Planning our next team meeting", 4},
		{"user title", `,"title":"My title"`, "My title", 3},
		{"summary", `,"summary":"updated summary of the meeting"`, "updated summary of the meeting", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := waveFixture(t)
			m := voiceModelStub{started: make(chan struct{}), release: make(chan struct{})}
			f.server.models = m
			t.Cleanup(func() {
				select {
				case <-m.release:
				default:
					close(m.release)
				}
				f.server.voiceTitles.Wait()
			})
			for _, id := range []string{"voice", "job"} {
				if err := f.server.repo.CreateTurn(t.Context(), nil, seams.Turn{ThreadID: "t", TurnID: id, UserID: f.user, Status: "SUCCEEDED"}); err != nil {
					t.Fatal(err)
				}
			}
			active := voiceBody(voiceBase + `,"revision":99,"title_status":"failed","turn_ids":["voice"],"job_turn_ids":["job"],"utterances":[{"id":"a","role":"assistant","text":"Plan the next team meeting","interrupted":true,"played_ms":100,"offset_ms":500}]`)
			if c := waveDecode[voiceCall](t, f.request("POST", voicePath, active, 200)); c.Revision != 1 || c.TitleStatus != "" {
				t.Fatal(c)
			}
			final := voiceBody(voiceBase + `,"ended_at":"2026-01-01T00:00:10Z"`)
			receipt := f.request("POST", voicePath, final, 200)
			if c := waveDecode[voiceCall](t, receipt); c.Revision != 2 || c.TitleStatus != "pending" || c.Title != "" {
				t.Fatal(c)
			}
			select {
			case <-m.started:
			case <-time.After(2 * time.Second):
				t.Fatal("title worker not started")
			}
			patched := waveDecode[voiceCall](t, f.request("PATCH", voicePath+"/c", voiceBody(`"feedback":"up","feedback_comment":"helpful"`+tc.patch), 200))
			if patched.Revision != 3 {
				t.Fatal(patched)
			}
			close(m.release)
			f.server.voiceTitles.Wait()
			if !bytes.Equal(receipt, f.request("POST", voicePath, final, 200)) {
				t.Fatal("replay changed")
			}
			c := waveDecode[struct{ Calls []voiceCall }](t, f.request("GET", voicePath, "", 200)).Calls[0]
			if c.Title != tc.title || c.TitleStatus != "ready" || c.Revision != tc.revision || c.Feedback != "up" || c.FeedbackComment != "helpful" || c.Summary != patched.Summary || strings.Join(c.TurnIDs, ",") != "voice" || strings.Join(c.JobTurnIDs, ",") != "job" || len(c.Utterances) != 1 || !c.Utterances[0].Interrupted || c.Utterances[0].PlayedMS != 100 || c.Utterances[0].OffsetMS != 500 {
				t.Fatal(c)
			}
		})
	}
}

func TestVoiceArchiveLimits(t *testing.T) {
	f, _ := waveFixture(t)
	for _, extra := range []string{`"utterances":[{"role":"system"}]`, `"utterances":[{"role":"user","text":"` + strings.Repeat("a", 128<<10) + `"}]`, `"utterances":[` + strings.Repeat(`{"role":"user"},`, 500) + `{"role":"user"}]`, `"feedback_comment":"` + strings.Repeat("界", 1001) + `"`} {
		f.request("POST", voicePath, voiceBody(voiceBase+","+extra), 400)
	}
	f.request("POST", voicePath, voiceBody(voiceBase+`,"job_turn_ids":["unknown"]`), 404)
	f.request("POST", voicePath, voiceBody(voiceBase+`,"summary":"Discuss the new release schedule","ended_at":"2026-01-01T00:01:00Z"`), 200)
	f.server.voiceTitles.Wait()
	c := waveDecode[voiceCall](t, f.request("PATCH", voicePath+"/c", voiceBody(`"feedback_comment":"`+strings.Repeat("界", 1000)+`"`), 200))
	if c.Title != "Discuss the new release schedule" || c.Revision != 3 {
		t.Fatal("missing fallback")
	}
}
