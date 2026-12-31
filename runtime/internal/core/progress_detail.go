package core

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

var (
	arithmetic       = regexp.MustCompile(`(?i)^(?:calculate |what is |计算|算一下|请计算)?\s*-?\d+(?:\.\d+)?(?:\s*[+*/×÷-]\s*-?\d+(?:\.\d+)?)+(?:\s*(?:=|是多少|等于多少))?[?？]?$`)
	weatherEN        = regexp.MustCompile(`(?i)^(?:(?:what's|what is|how's|how is|check|show me) )?(?:the )?(?:today's |tomorrow's |current )?weather(?: forecast)?(?: (?:in |for |at )([a-z ]+?))?(?: today| tomorrow| now)?[?？]?$`)
	weatherCityFirst = regexp.MustCompile(`^([A-Z][a-z]+(?: [A-Z][a-z]+){0,2}) (?i:weather(?: forecast)?(?: today| tomorrow| now)?)[?？]?$`)
	weatherSearch    = regexp.MustCompile(`(?i)^(?:weather (?:forecast )?([a-z ]+?)|([a-z ]+?) weather)(?: today| tomorrow| now)?$`)
	calendarDate     = regexp.MustCompile(`^\d{1,4}[-/]\d{1,2}[-/]\d{1,4}$`)
	weatherZH        = regexp.MustCompile(`^(?:请问|帮我查一下|查一下|查询)?(?:今天|今日|明天|现在)?([\p{Han}]{0,8}?)(?:今天|今日|明天|现在)?的?天气(?:预报|怎么样|如何|怎样)?[?？]?$`)
	socialQuery      = regexp.MustCompile(`(?i)\b(?:twitter|tweets?|x|who is|profile|from:)\b|推特|推文|是谁|^@[a-z]`)
	socialPrefix     = regexp.MustCompile(`(?i)^(?:(?:site:)?(?:twitter|x)(?:\.com)?|who is|profile of|推特)\s+`)
	socialSuffix     = regexp.MustCompile(`(?i)\s+(?:(?:latest |recent )?(?:tweets?|posts?|profile)|(?:on |site:)?(?:twitter|x)(?:\.com)?)$|(?:最新)?(?:推文|推特|是谁)$`)
	socialHandle     = regexp.MustCompile(`(?i)^(?:from:@?|@)([a-z0-9_]{1,15})$`)
	shortLabel       = regexp.MustCompile(`^(?:[A-Z][a-z]{1,15}(?: [A-Z][a-z]{1,15}){0,2}|[\p{Han}]{2,4})$`)
	unsafeLabel      = regexp.MustCompile(`(?i)secret|token|password|passwd|credential|key|bearer|cookie|auth|private|密码|密钥|令牌|\b(?:sudo|bash|sh|cat|curl|wget|git|ls|rm|echo|exec|python|powershell|cmd|site|filetype|inurl|and|or|not)\b`)
)

// Only publish short noun labels. Reject the entire candidate rather than
// truncating a URL, operator, credential or command into a plausible label.
func progressSubject(s string) string {
	if utf8.RuneCountInString(s) > 48 || !shortLabel.MatchString(s) || unsafeLabel.MatchString(s) || redact.Text(s) != s {
		return ""
	}
	return s
}

func weatherDetail(text string) *ProgressDetail {
	for _, pattern := range []*regexp.Regexp{weatherEN, weatherCityFirst, weatherZH} {
		if m := pattern.FindStringSubmatch(text); m != nil {
			city := m[1]
			switch strings.ToLower(city) {
			case "now", "today", "tomorrow", "here", "near me", "in my area", "当地", "本地":
				city = ""
			}
			return &ProgressDetail{Operation: "weather_lookup", Subject: progressSubject(city)}
		}
	}
	return nil
}

func intentDetail(text string) *ProgressDetail {
	if strings.HasPrefix(text, "[From human") {
		_, text, _ = strings.Cut(text, "\n")
	}
	text = strings.TrimSpace(text)
	if len(text) > 256 {
		return nil
	}
	if arithmetic.MatchString(text) && !calendarDate.MatchString(text) {
		return &ProgressDetail{Operation: "calculate"}
	}
	return weatherDetail(text)
}

func searchDetail(query string) *ProgressDetail {
	query = strings.TrimSpace(query)
	if len(query) > 256 {
		return &ProgressDetail{Operation: "web_search"}
	}
	if d := weatherDetail(query); d != nil {
		return d
	}
	if m := weatherSearch.FindStringSubmatch(query); m != nil {
		return &ProgressDetail{Operation: "weather_lookup", Subject: progressSubject(m[1] + m[2])}
	}
	if socialQuery.MatchString(query) {
		entity := socialPrefix.ReplaceAllString(query, "")
		// A platform qualifier can follow a post qualifier ("latest posts on X").
		for range 2 {
			entity = socialSuffix.ReplaceAllString(entity, "")
		}
		if m := socialHandle.FindStringSubmatch(entity); m != nil && !unsafeLabel.MatchString(m[1]) && redact.Text(m[1]) == m[1] {
			return &ProgressDetail{Operation: "social_search", Subject: m[1]}
		}
		if entity == query {
			entity = ""
		}
		return &ProgressDetail{Operation: "social_search", Subject: progressSubject(entity)}
	}
	return &ProgressDetail{Operation: "web_search"}
}

func evidenceTool(name string) bool {
	switch name {
	case "web_search", "web_fetch", "bot_read_history", "memory_recall", "desktop_screenshot", "desktop_action", "fs_read", "fs_tree", "fs_search", "artifact_read", "exec", "exec_pty":
		return true
	}
	return false
}

func toolDetail(name string, args json.RawMessage) *ProgressDetail {
	var operation string
	switch name {
	case "web_search", "bot_read_history":
		type searchArgs struct{ Query, Source string }
		var p searchArgs
		if json.Unmarshal(args, &p) != nil {
			p = searchArgs{}
		}
		if name == "web_search" {
			return searchDetail(p.Query)
		}
		switch {
		case p.Source == "voice":
			operation = "voice_history"
		case strings.TrimSpace(p.Query) != "":
			operation = "history_search"
		default:
			operation = "history_read"
		}
	case "web_fetch", "memory_save", "memory_recall":
		operation = name
	case "desktop_screenshot", "desktop_action":
		operation = "image_read"
	case "fs_read", "fs_tree", "fs_search", "artifact_read":
		operation = "file_read"
	case "fs_write", "apply_patch":
		operation = "file_write"
	case "exec", "exec_pty":
		operation = "run_command"
	case "bot_dispatch", "swarm_spawn":
		operation = "dispatch_peers"
	default:
		return nil
	}
	return &ProgressDetail{Operation: operation}
}

// Pick the first recognized call in model order before any parallel work starts.
func (b *Brain) toolProgress(ctx context.Context, turn *seams.Turn, calls []seams.ModelToolCall) {
	update := progressUpdate{status: "RUNNING", action: toolPhase(calls[0].Name)}
	for _, call := range calls {
		if detail := toolDetail(call.Name, call.Arguments); detail != nil {
			update.action, update.detail = toolPhase(call.Name), detail
			break
		}
	}
	b.updateProgress(ctx, turn, update)
}
