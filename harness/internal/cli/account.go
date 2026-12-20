package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
)

type Capabilities struct {
	APIMajor        int               `json:"api_major"`
	ContractVersion string            `json:"contract_version"`
	RuntimeVersion  string            `json:"runtime_version"`
	Features        map[string]bool   `json:"features"`
	Routing         map[string]string `json:"routing"`
	Budgets         map[string]int    `json:"budgets"`
	Streams         struct {
		UserFeed      bool `json:"user_feed"`
		DeltaResume   bool `json:"delta_resume"`
		UsageCounters int  `json:"usage_counters"`
	} `json:"streams"`
}

func (c *Client) GetCapabilities(ctx context.Context) (*Capabilities, error) {
	var caps Capabilities
	err := c.doJSON(ctx, "GET", "/v1/capabilities", nil, &caps)
	var api *APIError
	if errors.As(err, &api) && (api.StatusCode == 404 || api.StatusCode == 405) {
		return &Capabilities{APIMajor: 1, ContractVersion: "1.0.0", Features: map[string]bool{}}, nil
	}
	if err != nil {
		return nil, err
	}
	return &caps, nil
}

func listResource[T any](ctx context.Context, c *Client, path string, keys ...string) ([]T, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, "GET", path, nil, &raw); err != nil {
		return nil, err
	}
	return decodeList[T](raw, keys...)
}

func (c *Client) ListAccountBots(ctx context.Context, includeHidden bool) ([]Bot, error) {
	return listResource[Bot](ctx, c, "/v1/bots?include_hidden="+strconv.FormatBool(includeHidden), "bots")
}
func (c *Client) SetPrimaryBot(ctx context.Context, botID string) error {
	return c.doJSON(ctx, "PUT", "/v1/me/primary-bot", map[string]string{"bot_id": botID}, nil)
}
func (c *Client) GetOrCreateProjectThread(ctx context.Context, botID, sessionID, bindingKey string) (*Thread, error) {
	var result struct {
		Thread
		Bound *Thread `json:"thread"`
	}
	err := c.doJSON(ctx, "POST", "/v1/bots/"+url.PathEscape(botID)+"/threads/project", map[string]string{"session_id": sessionID, "workspace_binding_key": bindingKey}, &result)
	if err != nil {
		return nil, err
	}
	if result.Bound != nil {
		return result.Bound, nil
	}
	return &result.Thread, nil
}

type HistoryMessage struct {
	Seq     int64  `json:"seq"`
	Role    string `json:"role"`
	Text    string `json:"text"`
	Content string `json:"content"`
}

func (c *Client) history(ctx context.Context, path string, beforeSeq int64, limit int) ([]HistoryMessage, error) {
	q := url.Values{}
	if beforeSeq > 0 {
		q.Set("before_seq", strconv.FormatInt(beforeSeq, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(min(limit, 200)))
	}
	return listResource[HistoryMessage](ctx, c, path+"/history?"+q.Encode(), "messages", "history")
}
func (c *Client) GetThreadHistory(ctx context.Context, id string, beforeSeq int64, limit int) ([]HistoryMessage, error) {
	return c.history(ctx, "/v1/threads/"+url.PathEscape(id), beforeSeq, limit)
}
func (c *Client) GetBotHistory(ctx context.Context, id string, beforeSeq int64, limit int) ([]HistoryMessage, error) {
	return c.history(ctx, "/v1/bots/"+url.PathEscape(id), beforeSeq, limit)
}
func (c *Client) WakePersonalComputer(ctx context.Context) (*WakeCloudResp, error) {
	var result WakeCloudResp
	if err := c.doJSON(ctx, "POST", "/v1/me/computer/wake", struct{}{}, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
func (c *Client) wakeComputer(ctx context.Context, sessionID string) (*WakeCloudResp, error) {
	resp, err := c.WakePersonalComputer(ctx)
	if isNotFoundErr(err) {
		return c.WakeCloudWorkspace(ctx, sessionID, WakeCloudReq{})
	}
	return resp, err
}

func (c *Client) localThread(ctx context.Context, botID, sessionID, threadID, dir string) (string, error) {
	if botID == "" || dir == "" {
		return threadID, nil
	}
	caps, err := c.GetCapabilities(ctx)
	if err != nil {
		return "", err
	}
	if !caps.Features["project_threads"] {
		return threadID, nil
	}
	thread, err := c.GetOrCreateProjectThread(ctx, botID, sessionID, dir)
	if isNotFoundErr(err) {
		return threadID, nil
	}
	if err != nil {
		return "", err
	}
	if thread.ThreadID == "" {
		return "", errors.New("missing project thread ID")
	}
	return thread.ThreadID, nil
}

type Memory struct {
	ID      string `json:"memory_id,omitempty"`
	Key     string `json:"key"`
	Content string `json:"content"`
	Scope   string `json:"scope"`
	BotID   string `json:"bot_id,omitempty"`
}

func (c *Client) ListMemories(ctx context.Context, query string) ([]Memory, error) {
	path := "/v1/me/memories"
	if query != "" {
		path += "?q=" + url.QueryEscape(query)
	}
	return listResource[Memory](ctx, c, path, "memories")
}
func (c *Client) CreateMemory(ctx context.Context, key, content, scope, botID string) (*Memory, error) {
	var m Memory
	err := c.doJSON(ctx, "POST", "/v1/me/memories", Memory{Key: key, Content: content, Scope: scope, BotID: botID}, &m)
	return &m, err
}
func (c *Client) DeleteMemory(ctx context.Context, id string) error {
	return c.doJSON(ctx, "DELETE", "/v1/me/memories/"+url.PathEscape(id), nil, nil)
}

type Schedule struct {
	ID            string `json:"schedule_id"`
	RoutineID     string `json:"routine_id"`
	CronExpr      string `json:"cron_expr"`
	Timezone      string `json:"timezone"`
	ExecutionHint string `json:"execution_hint"`
	Prompt        string `json:"prompt"`
	Enabled       bool   `json:"enabled"`
}

func (c *Client) ListSchedules(ctx context.Context, botID string) ([]Schedule, error) {
	return listResource[Schedule](ctx, c, "/v1/bots/"+url.PathEscape(botID)+"/schedules", "schedules", "routines")
}
func (c *Client) CreateSchedule(ctx context.Context, botID, cronExpr, tz, execHint, prompt string) (*Schedule, error) {
	var s Schedule
	err := c.doJSON(ctx, "POST", "/v1/bots/"+url.PathEscape(botID)+"/schedules", map[string]string{"cron_expr": cronExpr, "timezone": tz, "execution_hint": execHint, "prompt": prompt}, &s)
	return &s, err
}
func (c *Client) UpdateSchedule(ctx context.Context, id string, enabled bool) error {
	return c.doJSON(ctx, "PATCH", "/v1/schedules/"+url.PathEscape(id), map[string]bool{"enabled": enabled}, nil)
}
func (c *Client) DeleteSchedule(ctx context.Context, id string) error {
	return c.doJSON(ctx, "DELETE", "/v1/schedules/"+url.PathEscape(id), nil, nil)
}

type Webhook struct {
	Channel string `json:"channel"`
	URL     string `json:"url"`
}

func (c *Client) ListWebhooks(ctx context.Context) ([]Webhook, error) {
	return listResource[Webhook](ctx, c, "/v1/me/webhooks", "webhooks")
}
func (c *Client) UpsertWebhook(ctx context.Context, channel, endpoint, secret string) error {
	body := map[string]string{"channel": channel, "url": endpoint}
	if secret != "" {
		body["secret"] = secret
	}
	return c.doJSON(ctx, "PUT", "/v1/me/webhooks", body, nil)
}

func (c *Client) UploadAttachmentFile(ctx context.Context, sessionID, workspaceID, filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("attachment must be a regular file")
	}
	typ := firstNonEmpty(mime.TypeByExtension(filepath.Ext(filePath)), "application/octet-stream")
	signed, err := c.PresignUpload(ctx, PresignUploadReq{SessionID: sessionID, WorkspaceID: workspaceID, Filename: info.Name(), SizeBytes: info.Size(), MimeType: typ})
	if err != nil {
		return "", err
	}
	if signed.ArtifactID == "" || signed.UploadURL == "" {
		return "", errors.New("incomplete presigned upload")
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", signed.UploadURL, f)
	if err != nil {
		return "", err
	}
	req.ContentLength = info.Size()
	req.Header.Set("Content-Type", typ)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("attachment upload: %s", resp.Status)
	}
	return signed.ArtifactID, nil
}
