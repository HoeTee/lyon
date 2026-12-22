package pluginv1

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type addReq struct {
	A int `json:"a"`
	B int `json:"b"`
}

type addResp struct {
	Sum int `json:"sum"`
}

func TestHandleTypedWrapperSuccessAndZeroArgs(t *testing.T) {
	h := Handle(func(ctx context.Context, req addReq) (addResp, error) {
		return addResp{Sum: req.A + req.B}, nil
	})

	out, err := h(context.Background(), json.RawMessage(`{"a":7,"b":35}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var got addResp
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got.Sum != 42 {
		t.Fatalf("expected sum 42, got %d", got.Sum)
	}

	// Empty or null args should cleanly produce zero-value Req.
	outZero, err := h(context.Background(), nil)
	if err != nil {
		t.Fatalf("nil args error: %v", err)
	}
	if err := json.Unmarshal(outZero, &got); err != nil || got.Sum != 0 {
		t.Fatalf("expected sum 0 for nil args, got %+v err=%v", got, err)
	}
	outNull, err := h(context.Background(), json.RawMessage(`null`))
	if err != nil {
		t.Fatalf("null args error: %v", err)
	}
	if err := json.Unmarshal(outNull, &got); err != nil || got.Sum != 0 {
		t.Fatalf("expected sum 0 for null args, got %+v err=%v", got, err)
	}
}

func TestHandleTypedWrapperErrors(t *testing.T) {
	// Invalid JSON fails decoding cleanly.
	h := Handle(func(ctx context.Context, req addReq) (addResp, error) {
		return addResp{}, nil
	})
	if _, err := h(context.Background(), json.RawMessage(`{"a":"not-int"}`)); err == nil || !strings.Contains(err.Error(), "decode tool request") {
		t.Fatalf("expected decode error, got %v", err)
	}

	// Handler error propagates unchanged.
	sentinel := errors.New("boom")
	hErr := Handle(func(ctx context.Context, req addReq) (addResp, error) {
		return addResp{}, sentinel
	})
	if _, err := hErr(context.Background(), json.RawMessage(`{}`)); !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}

	// Nil handler rejected safely.
	var nilFn func(context.Context, addReq) (addResp, error)
	if _, err := Handle(nilFn)(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatalf("expected error for nil handler")
	}
}

func TestPluginBusContractsRoundTrip(t *testing.T) {
	reg := RegisterReq{
		PluginID:    "crm-bridge",
		Name:        "CRM Bridge",
		Version:     "1.2.0",
		TenantScope: "GLOBAL",
		Transport:   "STREAMABLE_HTTP",
		Placement:   "CLOUD_GATEWAY",
		EndpointURL: "https://crm.example.com/mcp",
		Tools: []ToolContract{
			{
				Name:         "lookup_customer",
				Description:  "Look up customer record",
				InputSchema:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
				OutputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
				ReadOnlyHint: true,
				TimeoutMS:    5000,
			},
		},
		Hooks: []HookSpec{
			{ID: "audit-hook", Event: "post_tool", Endpoint: "https://audit.example.com/hook", Transport: "webhook", TimeoutMS: 1000, FailOpen: true},
		},
		TTLSeconds: 30,
	}
	b, err := json.Marshal(reg)
	if err != nil {
		t.Fatalf("marshal RegisterReq: %v", err)
	}
	var reg2 RegisterReq
	if err := json.Unmarshal(b, &reg2); err != nil {
		t.Fatalf("unmarshal RegisterReq: %v", err)
	}
	if reg2.PluginID != "crm-bridge" || len(reg2.Tools) != 1 || !reg2.Tools[0].ReadOnlyHint || len(reg2.Hooks) != 1 {
		t.Fatalf("RegisterReq roundtrip mismatch: %+v", reg2)
	}

	hb := HeartbeatReq{PluginID: "crm-bridge", Version: "1.2.0", TTLSeconds: 30, Status: "HEALTHY"}
	hbBytes, _ := json.Marshal(hb)
	var hb2 HeartbeatReq
	if err := json.Unmarshal(hbBytes, &hb2); err != nil || hb2.PluginID != hb.PluginID || hb2.TTLSeconds != 30 {
		t.Fatalf("HeartbeatReq roundtrip mismatch: %+v err=%v", hb2, err)
	}

	inv := InvokeReq{
		UserID:    "u1",
		Target:    "crm-bridge.lookup_customer",
		Arguments: json.RawMessage(`{"id":"c-1"}`),
	}
	invBytes, _ := json.Marshal(inv)
	var inv2 InvokeReq
	if err := json.Unmarshal(invBytes, &inv2); err != nil || inv2.Target != inv.Target {
		t.Fatalf("InvokeReq roundtrip mismatch: %+v err=%v", inv2, err)
	}

	resp := InvokeResp{
		PluginID:   "crm-bridge",
		ToolName:   "lookup_customer",
		Output:     `{"name":"Acme"}`,
		Data:       json.RawMessage(`{"name":"Acme"}`),
		DurationMS: 12,
	}
	respBytes, _ := json.Marshal(resp)
	var resp2 InvokeResp
	if err := json.Unmarshal(respBytes, &resp2); err != nil || resp2.Output != resp.Output || resp2.DurationMS != 12 {
		t.Fatalf("InvokeResp roundtrip mismatch: %+v err=%v", resp2, err)
	}
}
