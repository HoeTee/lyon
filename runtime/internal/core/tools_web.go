package core

import (
	"context"
	"encoding/json"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (b *Brain) execWebSearch(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.WebSearch == nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBSEARCH_UNAVAILABLE", Output: "web_search provider not configured"}, nil
	}
	var a struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	hits, err := b.WebSearch.Search(ctx, seams.WebSearchReq{Query: a.Query, MaxResults: a.MaxResults})
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBSEARCH_ERROR", Output: err.Error()}, nil
	}
	data, _ := json.Marshal(hits)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}

func (b *Brain) execWebFetch(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.WebSearch == nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBFETCH_UNAVAILABLE", Output: "web_fetch provider not configured"}, nil
	}
	var a struct {
		URL      string `json:"url"`
		MaxBytes int64  `json:"max_bytes"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	res, err := b.WebSearch.FetchClean(ctx, a.URL, a.MaxBytes)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBFETCH_ERROR", Output: err.Error()}, nil
	}
	data, _ := json.Marshal(res)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}
