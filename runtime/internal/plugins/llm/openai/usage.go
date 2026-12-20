package openai

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// internal/model decodes only the three aggregate counters. Observe the two
// detail counters before that decode, keeping the transport and state per call.
type usageTransport struct {
	base              http.RoundTripper
	cached, reasoning int
}

func (t *usageTransport) client(c *model.Client) *model.Client {
	clone := c.CloneWithMaxRetries(c.MaxRetries)
	hc := *c.HTTPClient
	t.base = hc.Transport
	if t.base == nil {
		t.base = http.DefaultTransport
	}
	hc.Transport = t
	clone.HTTPClient = &hc
	return clone
}

func (t *usageTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err != nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	body := resp.Body
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		data, err := io.ReadAll(body)
		body.Close()
		if err != nil {
			return nil, err
		}
		t.observe(data)
		resp.Body = io.NopCloser(bytes.NewReader(data))
	} else {
		resp.Body = &usageStream{Closer: body, source: bufio.NewReader(body), usage: t}
	}
	return resp, nil
}

// Pass through one SSE line at a time so read-ahead cannot attribute a later
// frame's counters to an earlier callback.
type usageStream struct {
	io.Closer
	source  *bufio.Reader
	usage   *usageTransport
	pending []byte
}

func (s *usageStream) Read(p []byte) (int, error) {
	if len(s.pending) == 0 {
		line, err := s.source.ReadBytes('\n')
		if len(line) == 0 {
			return 0, err
		}
		s.pending = line
		if bytes.Contains(line, []byte(`"usage"`)) {
			data := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("\ufeff")))
			s.usage.observe(bytes.TrimSpace(bytes.TrimPrefix(data, []byte("data:"))))
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

type tokenDetails struct {
	Cached    int `json:"cached_tokens"`
	Reasoning int `json:"reasoning_tokens"`
}
type wireUsage struct {
	tokenDetails
	Prompt     tokenDetails `json:"prompt_tokens_details"`
	Completion tokenDetails `json:"completion_tokens_details"`
	Input      tokenDetails `json:"input_tokens_details"`
	Output     tokenDetails `json:"output_tokens_details"`
}

func (t *usageTransport) observe(data []byte) {
	var frame struct {
		Usage    *wireUsage `json:"usage"`
		Response struct {
			Usage *wireUsage `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\ufeff")), &frame) != nil {
		return
	}
	if u := cmp.Or(frame.Usage, frame.Response.Usage); u != nil {
		t.cached = cmp.Or(u.Cached, u.Prompt.Cached, u.Input.Cached)
		t.reasoning = cmp.Or(u.Reasoning, u.Completion.Reasoning, u.Output.Reasoning)
	}
}
func (t *usageTransport) counts(u model.Usage) seams.ModelUsage {
	return seams.ModelUsage{TokensIn: u.PromptTokens, TokensOut: u.CompletionTokens, CachedTokens: t.cached, ReasoningTokens: t.reasoning, TotalTokens: u.TotalTokens}
}
func applyUsage(r *seams.ModelResp, u seams.ModelUsage) {
	r.TokensIn, r.TokensOut = u.TokensIn, u.TokensOut
	r.CachedTokens, r.ReasoningTokens, r.TotalTokens = u.CachedTokens, u.ReasoningTokens, u.TotalTokens
}
