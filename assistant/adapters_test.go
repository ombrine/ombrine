package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// ---------------------------------------------------------------------------
// Anthropic

func anthropicToolStream() []string {
	return named(
		"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[],"usage":{"input_tokens":472,"cache_read_input_tokens":100,"output_tokens":2}}}`,
		"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		"ping", `{"type": "ping"}`,
		"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Okay,"}}`,
		"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" checking."}}`,
		"content_block_stop", `{"type":"content_block_stop","index":0}`,
		"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_A","name":"get_weather","input":{}}}`,
		"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":""}}`,
		"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"location\":"}}`,
		"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":" \"San"}}`,
		"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":" Francisc"}}`,
		"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"o, CA\"}"}}`,
		"content_block_stop", `{"type":"content_block_stop","index":1}`,
		"content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_B","name":"get_time","input":{}}}`,
		"content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"tz\":\"PST\"}"}}`,
		"content_block_stop", `{"type":"content_block_stop","index":2}`,
		"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":89}}`,
		"message_stop", `{"type":"message_stop"}`,
	)
}

func TestAnthropicToolStream(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		writeSSE(w, anthropicToolStream()...)
	})
	p := &Anthropic{Endpoint: Endpoint{BaseURL: f.URL + "/v1", Key: testKey}}
	var c collect
	req := userReq("claude-test", "weather?")
	req.System = "be brief"
	req.Tools = []ToolSpec{{Name: "get_weather", Description: "w", Schema: json.RawMessage(`{"type":"object","properties":{"location":{"type":"string"}}}`)}}
	resp, err := p.Stream(ctxT(t), req, c.emit)
	if err != nil {
		t.Fatal(err)
	}
	if c.text.String() != "Okay, checking." || resp.Message.Text() != "Okay, checking." {
		t.Errorf("text %q / %q", c.text.String(), resp.Message.Text())
	}
	calls := resp.Message.Calls()
	if len(calls) != 2 || calls[0].ID != "toolu_A" || string(calls[0].Args) != `{"location": "San Francisco, CA"}` || calls[1].Name != "get_time" {
		t.Errorf("calls %+v", calls)
	}
	if strings.Join(c.starts, ",") != "get_weather,get_time" {
		t.Errorf("starts %v", c.starts)
	}
	if resp.Stop != StopToolUse || resp.Usage.OutputTokens != 89 || resp.Usage.InputTokens != 572 || resp.Usage.CachedInputTokens != 100 {
		t.Errorf("stop %s usage %+v", resp.Stop, resp.Usage)
	}
	rq := f.req(t, 0)
	if rq.Path != "/v1/messages" || rq.Header.Get("x-api-key") != testKey || rq.Header.Get("anthropic-version") != AnthropicVersion || rq.Header.Get("Authorization") != "" {
		t.Errorf("request %s headers %v", rq.Path, rq.Header)
	}
	body := rq.json(t)
	if body["stream"] != true || body["model"] != "claude-test" {
		t.Errorf("body %v", body)
	}
	sys := body["system"].([]any)[0].(map[string]any)
	if sys["text"] != "be brief" || sys["cache_control"] == nil {
		t.Errorf("system %v", sys)
	}

	// replay: tool results go back as tool_result blocks in a user turn
	req2 := &Request{Model: "claude-test", Messages: []Message{
		TextMessage(RoleUser, "weather?"), resp.Message,
		{Role: RoleUser, Parts: []Part{
			{Kind: PartToolResult, Result: &ToolResult{CallID: "toolu_A", Name: "get_weather", Content: []Part{{Kind: PartText, Text: "sunny"}, {Kind: PartImage, Image: &Image{MIME: "image/png", Data: []byte{1, 2}}}}}},
			{Kind: PartToolResult, Result: &ToolResult{CallID: "toolu_B", Name: "get_time", IsError: true, Content: []Part{{Kind: PartText, Text: "no clock"}}}},
		}},
	}}
	if _, err := p.Stream(ctxT(t), req2, nil); err != nil {
		t.Fatal(err)
	}
	b2 := string(f.req(t, 1).Body)
	for _, want := range []string{`"type":"tool_use","id":"toolu_A","name":"get_weather","input":{"location":"San Francisco, CA"}`,
		`"type":"tool_result","tool_use_id":"toolu_A"`, `"media_type":"image/png"`, `"tool_use_id":"toolu_B"`, `"is_error":true`} {
		if !strings.Contains(b2, want) {
			t.Errorf("replay body lacks %s:\n%s", want, b2)
		}
	}
}

func TestAnthropicThinkingReplayAndErrors(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		switch n {
		case 0:
			writeSSE(w, named(
				"message_start", `{"type":"message_start","message":{"model":"m","usage":{"input_tokens":5}}}`,
				"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
				"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`,
				"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"SIG123"}}`,
				"content_block_stop", `{"type":"content_block_stop","index":0}`,
				"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
				"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi"}}`,
				"content_block_stop", `{"type":"content_block_stop","index":1}`,
				"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
				"message_stop", `{"type":"message_stop"}`)...)
		case 1:
			writeSSE(w, "event: error\ndata: {\"type\": \"error\", \"error\": {\"type\": \"overloaded_error\", \"message\": \"Overloaded\"}}")
		default:
			writeSSE(w, "event: message_start\ndata: {not json")
		}
	})
	p := &Anthropic{Endpoint: Endpoint{BaseURL: f.URL, Key: testKey}}
	resp, err := p.Stream(ctxT(t), userReq("m", "x"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != StopEnd || resp.Message.Text() != "hi" {
		t.Errorf("resp %+v", resp)
	}
	resp.Message.Model = "m"
	_, err = p.Stream(ctxT(t), &Request{Model: "m", Messages: []Message{TextMessage(RoleUser, "x"), resp.Message, TextMessage(RoleUser, "y")}}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Type != "overloaded_error" || !ae.Retryable {
		t.Errorf("want overloaded error, got %v", err)
	}
	if b := string(f.req(t, 1).Body); !strings.Contains(b, `"signature":"SIG123"`) || !strings.Contains(b, `"thinking":"hmm"`) {
		t.Errorf("thinking block not replayed: %s", b)
	}
	if _, err := p.Stream(ctxT(t), userReq("m", "x"), nil); !errors.Is(err, ErrMalformed) {
		t.Errorf("malformed: %v", err)
	}
}

// ---------------------------------------------------------------------------
// HTTP errors and retries (shared by every adapter)

func TestHTTPErrors(t *testing.T) {
	quickRetries(t)
	var mu sync.Mutex
	perPath := map[string]int{}
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		mu.Lock()
		n := perPath[r.URL.Path]
		perPath[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/unauth/chat/completions":
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Incorrect API key provided: `+testKey+`","type":"invalid_request_error","code":"invalid_api_key"}}`)
		case "/later/chat/completions":
			if n%2 == 0 {
				w.Header().Set("Retry-After", "0.01")
				w.WriteHeader(429)
				io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_error"}}`)
				return
			}
			writeSSE(w, data(`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, "[DONE]")...)
		case "/ms/chat/completions":
			if n%2 == 0 {
				w.Header().Set("retry-after-ms", "5")
				w.WriteHeader(529)
				io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
				return
			}
			writeSSE(w, data(`{"choices":[{"index":0,"delta":{"content":"ok2"},"finish_reason":"stop"}]}`, "[DONE]")...)
		case "/far/chat/completions":
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"quota window"}}`)
		case "/quota/chat/completions":
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota"}}`)
		case "/always503/chat/completions":
			w.WriteHeader(503)
			io.WriteString(w, `<html>bad gateway</html>`)
		case "/gemini/chat/completions":
			w.WriteHeader(400)
			io.WriteString(w, `[{"error":{"code":400,"message":"API key not valid","status":"INVALID_ARGUMENT"}}]`)
		}
	})
	mk := func(path string) *OpenAIChat {
		return &OpenAIChat{Endpoint: Endpoint{BaseURL: f.URL + path, Key: testKey}}
	}
	_, err := mk("/unauth").Stream(ctxT(t), userReq("m", "x"), nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 401 || ae.Type != "invalid_request_error" || ae.Retryable {
		t.Fatalf("401: %v", err)
	}
	if strings.Contains(err.Error(), testKey) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("key leaked or not redacted: %v", err)
	}
	var c collect
	resp, err := mk("/later").Stream(ctxT(t), userReq("m", "x"), c.emit)
	if err != nil || resp.Message.Text() != "ok" || c.retry != 1 {
		t.Errorf("429 retry: %v %v retries=%d", err, resp, c.retry)
	}
	resp, err = mk("/ms").Stream(ctxT(t), userReq("m", "x"), nil)
	if err != nil || resp.Message.Text() != "ok2" {
		t.Errorf("529 retry: %v", err)
	}
	start := time.Now()
	_, err = mk("/far").Stream(ctxT(t), userReq("m", "x"), nil)
	if !errors.As(err, &ae) || ae.Status != 429 || !strings.Contains(err.Error(), "asks to wait") || time.Since(start) > time.Second {
		t.Errorf("far retry-after: %v", err)
	}
	n0 := f.count()
	_, err = mk("/quota").Stream(ctxT(t), userReq("m", "x"), nil)
	if !errors.As(err, &ae) || ae.Retryable || f.count() != n0+1 {
		t.Errorf("quota must not retry: %v (%d requests)", err, f.count()-n0)
	}
	n0 = f.count()
	_, err = mk("/always503").Stream(ctxT(t), userReq("m", "x"), nil)
	if !errors.As(err, &ae) || ae.Status != 503 || f.count()-n0 != maxRetries+1 {
		t.Errorf("503: %v after %d requests", err, f.count()-n0)
	}
	_, err = mk("/gemini").Stream(ctxT(t), userReq("m", "x"), nil)
	if !errors.As(err, &ae) || ae.Type != "INVALID_ARGUMENT" || ae.Message != "API key not valid" {
		t.Errorf("array error body: %v", err)
	}
}

func TestNoRedirects(t *testing.T) {
	var hit bool
	other := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { hit = true })
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	})
	p := &Anthropic{Endpoint: Endpoint{BaseURL: f.URL, Key: testKey}}
	if _, err := p.Stream(ctxT(t), userReq("m", "x"), nil); err == nil {
		t.Error("redirect followed")
	}
	if hit {
		t.Error("request (with the key) sent to the redirect target")
	}
}

func TestRetryAfterParse(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := http.Header{}
	h.Set("Retry-After", "7")
	if d := retryAfter(h, now); d != 7*time.Second {
		t.Errorf("seconds: %v", d)
	}
	h.Set("Retry-After", now.Add(30*time.Second).Format(http.TimeFormat))
	if d := retryAfter(h, now); d != 30*time.Second {
		t.Errorf("date: %v", d)
	}
	h.Set("retry-after-ms", "250")
	if d := retryAfter(h, now); d != 250*time.Millisecond {
		t.Errorf("ms: %v", d)
	}
	h = http.Header{}
	h.Set("Retry-After", "-5")
	if d := retryAfter(h, now); d != 0 {
		t.Errorf("negative: %v", d)
	}
}

// ---------------------------------------------------------------------------
// OpenAI Chat Completions

func TestOpenAIParallelToolCalls(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		writeSSE(w, append([]string{": OPENROUTER PROCESSING"}, data(
			`{"id":"c1","model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
			`{"id":"c1","choices":[{"index":0,"delta":{"content":"Let me look."}}]}`,
			`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"browser_click","arguments":""}}]}}]}`,
			`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"browser_type","arguments":"{\"te"}}]}}]}`,
			`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"ref\":"}}]}}]}`,
			`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"xt\":\"hi\"}"}}]}}]}`,
			`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"e1\"}"}}]}}]}`,
			`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":2,"id":"call_c","type":"function","function":{"name":"browser_snapshot","arguments":"{}"}}]}}]}`,
			`{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"id":"c1","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":64}}}`,
			"[DONE]")...)...)
	})
	p := &OpenAIChat{Endpoint: Endpoint{BaseURL: f.URL + "/v1", Key: testKey}, MaxTokensField: "max_completion_tokens"}
	var c collect
	req := userReq("gpt-test", "do it")
	req.MaxTokens = 123
	req.Tools = []ToolSpec{{Name: "browser_click", Schema: json.RawMessage(`{"type":"object"}`)}}
	resp, err := p.Stream(ctxT(t), req, c.emit)
	if err != nil {
		t.Fatal(err)
	}
	calls := resp.Message.Calls()
	if len(calls) != 3 || calls[0].ID != "call_a" || string(calls[0].Args) != `{"ref":"e1"}` ||
		calls[1].Name != "browser_type" || string(calls[1].Args) != `{"text":"hi"}` || calls[2].ID != "call_c" {
		t.Fatalf("calls %+v", calls)
	}
	if resp.Stop != StopToolUse || resp.Usage.InputTokens != 100 || resp.Usage.OutputTokens != 20 || resp.Usage.CachedInputTokens != 64 || resp.Model != "gpt-test" {
		t.Errorf("stop %s usage %+v model %q", resp.Stop, resp.Usage, resp.Model)
	}
	if len(c.starts) != 3 {
		t.Errorf("starts %v", c.starts)
	}
	rq := f.req(t, 0)
	body := rq.json(t)
	if rq.Path != "/v1/chat/completions" || rq.Header.Get("Authorization") != "Bearer "+testKey || body["max_completion_tokens"].(float64) != 123 || body["max_tokens"] != nil {
		t.Errorf("request %s %v", rq.Path, body)
	}
	if so, _ := body["stream_options"].(map[string]any); so["include_usage"] != true {
		t.Errorf("stream_options %v", body["stream_options"])
	}
	tools := body["tools"].([]any)[0].(map[string]any)
	if tools["type"] != "function" || tools["function"].(map[string]any)["name"] != "browser_click" {
		t.Errorf("tools %v", tools)
	}

	// replay with results, one carrying a screenshot
	req2 := &Request{Model: "gpt-test", System: "sys", Messages: []Message{
		TextMessage(RoleUser, "do it"), resp.Message,
		{Role: RoleUser, Parts: []Part{
			{Kind: PartToolResult, Result: &ToolResult{CallID: "call_a", Name: "browser_click", Content: []Part{{Kind: PartText, Text: "clicked"}}}},
			{Kind: PartToolResult, Result: &ToolResult{CallID: "call_b", Name: "browser_type", IsError: true, Content: []Part{{Kind: PartText, Text: "no field"}}}},
			{Kind: PartToolResult, Result: &ToolResult{CallID: "call_c", Name: "browser_screenshot", Content: []Part{{Kind: PartImage, Image: &Image{MIME: "image/png", Data: []byte("PNG")}}}}},
		}},
	}}
	if _, err := p.Stream(ctxT(t), req2, nil); err != nil {
		t.Fatal(err)
	}
	var b2 struct {
		Messages []map[string]any `json:"messages"`
	}
	json.Unmarshal(f.req(t, 1).Body, &b2)
	roles := []string{}
	for _, m := range b2.Messages {
		roles = append(roles, m["role"].(string))
	}
	if strings.Join(roles, ",") != "system,user,assistant,tool,tool,tool,user" {
		t.Fatalf("roles %v", roles)
	}
	if b2.Messages[4]["content"] != "Error: no field" || b2.Messages[3]["tool_call_id"] != "call_a" {
		t.Errorf("tool messages %v %v", b2.Messages[3], b2.Messages[4])
	}
	last, _ := json.Marshal(b2.Messages[6]["content"])
	if !strings.Contains(string(last), `"image_url":{"url":"data:image/png;base64,UE5H"}`) {
		t.Errorf("image follow-up %s", last)
	}
	tc, _ := json.Marshal(b2.Messages[2]["tool_calls"])
	if !strings.Contains(string(tc), `"arguments":"{\"ref\":\"e1\"}"`) {
		t.Errorf("assistant tool_calls %s", tc)
	}
}

func TestOpenAIQuirks(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		switch n {
		case 0: // mid-stream OpenRouter error
			writeSSE(w, data(`{"choices":[{"index":0,"delta":{"content":"par"}}]}`,
				`{"error":{"code":502,"message":"upstream died"},"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`)...)
		case 1: // EOF after finish_reason without [DONE]; tool call without index, whole (xAI style), reasoning_content
			writeSSE(w, data(`{"choices":[{"index":0,"delta":{"reasoning_content":"think"}}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"id":"x1","function":{"name":"t","arguments":"{\"a\":1}"}}]}}]}`,
				`{"choices":[{"index":0,"delta":{"tool_calls":[{"id":"x2","function":{"name":"u","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)...)
		case 2: // EOF without any finish
			writeSSE(w, data(`{"choices":[{"index":0,"delta":{"content":"cut"}}]}`)...)
		case 3:
			writeSSE(w, data(`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, "[DONE]")...)
		}
	})
	p := &OpenAIChat{Endpoint: Endpoint{BaseURL: f.URL, Key: testKey}, MaxTokensField: "max_tokens", NoStreamOptions: true, ShortIDs: true}
	_, err := p.Stream(ctxT(t), userReq("m", "x"), nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Message != "upstream died" {
		t.Errorf("mid-stream error: %v", err)
	}
	resp, err := p.Stream(ctxT(t), userReq("m", "x"), nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := resp.Message.Calls()
	if len(calls) != 2 || calls[0].ID != "x1" || calls[1].Name != "u" || string(calls[0].Args) != `{"a":1}` {
		t.Errorf("calls %+v", calls)
	}
	if _, err := p.Stream(ctxT(t), userReq("m", "x"), nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncated stream: %v", err)
	}
	// replay: Mistral ids, reasoning_content to the same model, no stream_options, max_tokens
	resp.Message.Model = "m"
	req := &Request{Model: "m", MaxTokens: 50, Messages: []Message{TextMessage(RoleUser, "x"), resp.Message, {Role: RoleUser, Parts: []Part{
		{Kind: PartToolResult, Result: &ToolResult{CallID: "x1", Name: "t", Content: []Part{{Kind: PartText, Text: "r"}}}},
		{Kind: PartToolResult, Result: &ToolResult{CallID: "x2", Name: "u"}},
	}}}}
	if _, err := p.Stream(ctxT(t), req, nil); err != nil {
		t.Fatal(err)
	}
	body := f.req(t, 3).json(t)
	if body["stream_options"] != nil || body["max_tokens"].(float64) != 50 {
		t.Errorf("quirk fields %v", body)
	}
	msgs := body["messages"].([]any)
	am := msgs[1].(map[string]any)
	if am["reasoning_content"] != "think" {
		t.Errorf("reasoning_content not replayed: %v", am)
	}
	id0 := am["tool_calls"].([]any)[0].(map[string]any)["id"].(string)
	if !shortIDRe.MatchString(id0) || msgs[2].(map[string]any)["tool_call_id"] != id0 {
		t.Errorf("short ids: call %q result %v", id0, msgs[2])
	}
	if msgs[3].(map[string]any)["content"] != "(no output)" {
		t.Errorf("empty result %v", msgs[3])
	}
}

// ---------------------------------------------------------------------------
// OpenAI Responses

func TestResponsesStreamAndReplay(t *testing.T) {
	reasoning := `{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"ENC=="}`
	fc1 := `{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_1","name":"browser_snapshot","arguments":"{}"}`
	fc2 := `{"id":"fc_2","type":"function_call","status":"completed","call_id":"call_2","name":"browser_click","arguments":"{\"ref\":\"e3\"}"}`
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 0 {
			writeSSE(w, data(
				`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`,
				`{"type":"response.output_item.done","output_index":0,"item":`+reasoning+`}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`,
				`{"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"content_index":0,"delta":"Look"}`,
				`{"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"content_index":0,"delta":"ing."}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"Looking."}]}}`,
				`{"type":"response.output_item.added","output_index":2,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"browser_snapshot","arguments":""}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":2,"delta":"{}"}`,
				`{"type":"response.output_item.done","output_index":2,"item":`+fc1+`}`,
				`{"type":"response.output_item.done","output_index":3,"item":`+fc2+`}`,
				`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-r","status":"completed","usage":{"input_tokens":50,"output_tokens":10,"input_tokens_details":{"cached_tokens":5}}}}`)...)
			return
		}
		if n == 1 {
			writeSSE(w, "event: response.failed\ndata: "+`{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"boom"}}}`)
			return
		}
		writeSSE(w, data(`{"type":"error","code":"rate_limit_exceeded","message":"too fast"}`)...)
	})
	p := &Responses{Endpoint: Endpoint{BaseURL: f.URL, Key: testKey}}
	var c collect
	resp, err := p.Stream(ctxT(t), &Request{Model: "gpt-r", System: "sys", Messages: []Message{TextMessage(RoleUser, "go")},
		Tools: []ToolSpec{{Name: "browser_click", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}}}, c.emit)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Text() != "Looking." || c.text.String() != "Looking." {
		t.Errorf("text %q", resp.Message.Text())
	}
	calls := resp.Message.Calls()
	if len(calls) != 2 || calls[0].ID != "call_1" || calls[1].Name != "browser_click" || string(calls[1].Args) != `{"ref":"e3"}` {
		t.Errorf("calls %+v", calls)
	}
	if resp.Stop != StopToolUse || resp.Usage.InputTokens != 50 || resp.Usage.CachedInputTokens != 5 {
		t.Errorf("stop %s usage %+v", resp.Stop, resp.Usage)
	}
	body := f.req(t, 0).json(t)
	if body["store"] != false || body["instructions"] != "sys" || body["stream"] != true {
		t.Errorf("body %v", body)
	}
	if tl := body["tools"].([]any)[0].(map[string]any); tl["type"] != "function" || tl["name"] != "browser_click" {
		t.Errorf("tools flat %v", tl)
	}
	resp.Message.Model = "gpt-r"
	req2 := &Request{Model: "gpt-r", Messages: []Message{TextMessage(RoleUser, "go"), resp.Message, {Role: RoleUser, Parts: []Part{
		{Kind: PartToolResult, Result: &ToolResult{CallID: "call_1", Name: "browser_snapshot", Content: []Part{{Kind: PartText, Text: "tree"}}}},
		{Kind: PartToolResult, Result: &ToolResult{CallID: "call_2", Name: "browser_click", Content: []Part{{Kind: PartText, Text: "see"}, {Kind: PartImage, Image: &Image{MIME: "image/png", Data: []byte("x")}}}}},
	}}}}
	_, err = p.Stream(ctxT(t), req2, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Message != "boom" || !ae.Retryable {
		t.Errorf("failed event: %v", err)
	}
	var b2 struct {
		Input []json.RawMessage `json:"input"`
		Store bool              `json:"store"`
	}
	json.Unmarshal(f.req(t, 1).Body, &b2)
	if len(b2.Input) != 7 {
		t.Fatalf("input items %d: %s", len(b2.Input), f.req(t, 1).Body)
	}
	if string(b2.Input[1]) != reasoning || string(b2.Input[3]) != fc1 || string(b2.Input[4]) != fc2 {
		t.Errorf("output items not replayed verbatim:\n%s\n%s", b2.Input[1], b2.Input[3])
	}
	if !strings.Contains(string(b2.Input[5]), `"type":"function_call_output"`) || !strings.Contains(string(b2.Input[5]), `"output":"tree"`) {
		t.Errorf("output item %s", b2.Input[5])
	}
	if !strings.Contains(string(b2.Input[6]), `"input_image"`) {
		t.Errorf("image output %s", b2.Input[6])
	}
	// another model: no opaque replay, rebuilt items
	req2.Model = "other"
	p.Stream(ctxT(t), req2, nil)
	if b := string(f.req(t, 2).Body); strings.Contains(b, "ENC==") || !strings.Contains(b, `"call_id":"call_1","name":"browser_snapshot","type":"function_call"`) {
		t.Errorf("cross-model replay: %s", b)
	}
	if _, err := p.Stream(ctxT(t), userReq("m", "x"), nil); !errors.As(err, &ae) || ae.Type != "rate_limit_exceeded" {
		t.Errorf("error event: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Gemini

func TestGeminiStreamAndSignatures(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		switch n {
		case 0:
			writeSSE(w, data(
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"Check"}]}}],"modelVersion":"gemini-t"}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"ing."}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get_a","args":{"x":1}},"thoughtSignature":"SIG_A"},{"functionCall":{"name":"get_b","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":7,"thoughtsTokenCount":3,"cachedContentTokenCount":10}}`)...)
		case 1:
			writeSSE(w, data(`{"candidates":[{"content":{"role":"model","parts":[{"text":"done"},{"text":"","thoughtSignature":"SIG_T"}]},"finishReason":"STOP"}]}`)...)
		case 2:
			writeSSE(w, data(`{"promptFeedback":{"blockReason":"SAFETY"}}`)...)
		case 3:
			writeSSE(w, data(`{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL","finishMessage":"bad call"}]}`)...)
		default:
			writeSSE(w, data(`{"error":{"code":429,"message":"Resource exhausted","status":"RESOURCE_EXHAUSTED"}}`)...)
		}
	})
	p := &Gemini{Endpoint: Endpoint{BaseURL: f.URL + "/v1beta", Key: testKey}}
	schema := json.RawMessage(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","additionalProperties":false,
		"properties":{"ref":{"type":"string","description":"r"},"n":{"type":["integer","null"]},"opt":{"type":"string","enum":["a","b"]},"arr":{"type":"array","items":{"type":"object","properties":{"v":{"type":"string"}},"additionalProperties":false}}},"required":["ref","ghost"]}`)
	req := &Request{Model: "gemini-t", System: "sys", MaxTokens: 99, Messages: []Message{TextMessage(RoleUser, "hi")},
		Tools: []ToolSpec{{Name: "get_a", Description: "a", Schema: schema}, {Name: "get_b", Schema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}}}
	resp, err := p.Stream(ctxT(t), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := resp.Message.Calls()
	if resp.Message.Text() != "Checking." || len(calls) != 2 || calls[0].Name != "get_a" || string(calls[0].Args) != `{"x":1}` || resp.Stop != StopToolUse {
		t.Fatalf("resp %+v calls %+v", resp, calls)
	}
	if resp.Usage.InputTokens != 40 || resp.Usage.OutputTokens != 10 || resp.Usage.CachedInputTokens != 10 {
		t.Errorf("usage %+v", resp.Usage)
	}
	rq := f.req(t, 0)
	if rq.Path != "/v1beta/models/gemini-t:streamGenerateContent" || rq.RawQuery != "alt=sse" || rq.Header.Get("x-goog-api-key") != testKey || strings.Contains(rq.RawQuery, "key=") {
		t.Errorf("request %s?%s headers %v", rq.Path, rq.RawQuery, rq.Header)
	}
	b0 := string(rq.Body)
	for _, bad := range []string{"additionalProperties", "$schema", "ghost"} {
		if strings.Contains(b0, bad) {
			t.Errorf("schema keeps %s: %s", bad, b0)
		}
	}
	for _, want := range []string{`"nullable":true`, `"systemInstruction":{"parts":[{"text":"sys"}]}`, `"maxOutputTokens":99`, `"required":["ref"]`} {
		if !strings.Contains(b0, want) {
			t.Errorf("body lacks %s: %s", want, b0)
		}
	}
	var decl struct {
		Tools []struct {
			FunctionDeclarations []map[string]any `json:"functionDeclarations"`
		} `json:"tools"`
	}
	json.Unmarshal(rq.Body, &decl)
	if fd := decl.Tools[0].FunctionDeclarations; len(fd) != 2 || fd[1]["parameters"] != nil {
		t.Errorf("empty-object tool should have no parameters: %v", fd)
	}

	// second turn: the signature on the first call is echoed, results follow the calls
	resp.Message.Model = "gemini-t"
	req2 := &Request{Model: "gemini-t", Messages: []Message{TextMessage(RoleUser, "hi"), resp.Message, {Role: RoleUser, Parts: []Part{
		{Kind: PartToolResult, Result: &ToolResult{CallID: calls[0].ID, Name: "get_a", Content: []Part{{Kind: PartText, Text: "A"}, {Kind: PartImage, Image: &Image{MIME: "image/png", Data: []byte("i")}}}}},
		{Kind: PartToolResult, Result: &ToolResult{CallID: calls[1].ID, Name: "get_b", IsError: true, Content: []Part{{Kind: PartText, Text: "nope"}}}},
	}}}}
	resp2, err := p.Stream(ctxT(t), req2, nil)
	if err != nil {
		t.Fatal(err)
	}
	var b1 struct {
		Contents []struct {
			Role  string           `json:"role"`
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	json.Unmarshal(f.req(t, 1).Body, &b1)
	if len(b1.Contents) != 3 || b1.Contents[1].Role != "model" {
		t.Fatalf("contents %s", f.req(t, 1).Body)
	}
	mp := b1.Contents[1].Parts
	if len(mp) != 3 || mp[1]["thoughtSignature"] != "SIG_A" || mp[2]["thoughtSignature"] != nil {
		t.Errorf("signatures not replayed exactly: %v", mp)
	}
	if fc := mp[1]["functionCall"].(map[string]any); fc["id"] != nil {
		t.Errorf("made-up id echoed: %v", fc)
	}
	up := b1.Contents[2].Parts
	if up[0]["functionResponse"] == nil || up[1]["functionResponse"] == nil || up[2]["text"] == nil || up[3]["inlineData"] == nil {
		t.Errorf("user parts order: %v", up)
	}
	if fr := up[1]["functionResponse"].(map[string]any); fr["response"].(map[string]any)["error"] != "nope" {
		t.Errorf("error response %v", fr)
	}
	if resp2.Message.Text() != "done" || resp2.Message.Parts[0].Sig != "SIG_T" {
		t.Errorf("text signature %+v", resp2.Message.Parts)
	}
	// other model: signatures dropped
	req2.Model = "gemini-other"
	_, err = p.Stream(ctxT(t), req2, nil)
	if !errors.As(err, new(*APIError)) {
		t.Errorf("blocked prompt: %v", err)
	}
	if strings.Contains(string(f.req(t, 2).Body), "SIG_A") {
		t.Error("signature replayed to another model")
	}
	if _, err := p.Stream(ctxT(t), userReq("gemini-t", "x"), nil); err == nil || !strings.Contains(err.Error(), "bad call") {
		t.Errorf("malformed call: %v", err)
	}
	var ae *APIError
	if _, err := p.Stream(ctxT(t), userReq("gemini-t", "x"), nil); !errors.As(err, &ae) || !ae.Retryable {
		t.Errorf("in-stream 429: %v", err)
	}
	if _, err := p.Stream(ctxT(t), userReq("../evil", "x"), nil); err == nil {
		t.Error("model path traversal accepted")
	}
}

func TestGeminiListModels(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.URL.Query().Get("pageToken") == "" {
			io.WriteString(w, `{"models":[{"name":"models/gemini-a","displayName":"A","inputTokenLimit":1000,"supportedGenerationMethods":["generateContent"]},{"name":"models/embed","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"p2"}`)
			return
		}
		io.WriteString(w, `{"models":[{"name":"models/gemini-b","supportedGenerationMethods":["generateContent","countTokens"]},{"name":"models/bad id!","supportedGenerationMethods":["generateContent"]}]}`)
	})
	p := &Gemini{Endpoint: Endpoint{BaseURL: f.URL, Key: testKey}}
	ms, err := p.ListModels(ctxT(t))
	if err != nil || len(ms) != 2 || ms[0].ID != "gemini-a" || ms[0].Context != 1000 || ms[1].ID != "gemini-b" {
		t.Errorf("models %+v %v", ms, err)
	}
}

// ---------------------------------------------------------------------------
// limits through the adapters

func TestAdapterLimits(t *testing.T) {
	big := strings.Repeat("x", 3000)
	streams := map[API][]string{
		APIOpenAI:    data(`{"choices":[{"index":0,"delta":{"content":"`+big+`"}}]}`, "[DONE]"),
		APIAnthropic: named("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"`+big+`"}}`),
		APIGemini:    data(`{"candidates":[{"content":{"parts":[{"text":"` + big + `"}]}}]}`),
		APIResponses: data(`{"type":"response.output_text.delta","output_index":0,"delta":"` + big + `"}`),
	}
	for api, evs := range streams {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { writeSSE(w, evs...) })
		ep := Endpoint{BaseURL: f.URL, Key: testKey, Limits: smallLimits(func(l *Limits) { l.MaxText = 1000 })}
		p := providerFor(api, ep)
		if _, err := p.Stream(ctxT(t), userReq("m", "x"), nil); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s text cap: %v", api, err)
		}
		ep.Limits = smallLimits(func(l *Limits) { l.MaxLine = 500 })
		p = providerFor(api, ep)
		if _, err := p.Stream(ctxT(t), userReq("m", "x"), nil); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s line cap: %v", api, err)
		}
	}
	// too many tool calls
	var evs []string
	for i := 0; i < 10; i++ {
		evs = append(evs, fmt.Sprintf(`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":%d,"id":"c%d","function":{"name":"t","arguments":"{}"}}]}}]}`, i, i))
	}
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) { writeSSE(w, evs...) })
	p := &OpenAIChat{Endpoint: Endpoint{BaseURL: f.URL, Limits: smallLimits(func(l *Limits) { l.MaxCalls = 4 })}}
	if _, err := p.Stream(ctxT(t), userReq("m", "x"), nil); !errors.Is(err, ErrTooLarge) {
		t.Errorf("call cap: %v", err)
	}
}

func TestStalledProvider(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		writeSSE(w, data(`{"choices":[{"index":0,"delta":{"content":"a"}}]}`)...)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	p := &OpenAIChat{Endpoint: Endpoint{BaseURL: f.URL, Limits: smallLimits(func(l *Limits) { l.Idle = 150 * time.Millisecond })}}
	start := time.Now()
	if _, err := p.Stream(ctxT(t), userReq("m", "x"), nil); !errors.Is(err, ErrStalled) {
		t.Errorf("want ErrStalled, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
}

func providerFor(api API, ep Endpoint) Provider {
	switch api {
	case APIAnthropic:
		return &Anthropic{Endpoint: ep}
	case APIGemini:
		return &Gemini{Endpoint: ep}
	case APIResponses:
		return &Responses{Endpoint: ep}
	}
	return &OpenAIChat{Endpoint: ep}
}

// ---------------------------------------------------------------------------
// presets

func TestPresetsAndHeaders(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			io.WriteString(w, `{"object":"list","data":[{"id":"m1","context_length":5},{"id":"m1"},{"id":"bad id"}]}`)
			return
		}
		writeSSE(w, data(`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, "[DONE]")...)
	})
	// OpenCode Go routes by model family and sends the session header
	cases := []struct {
		model string
		api   API
		base  string
	}{
		{"deepseek-v4.1-flash", APIOpenAI, "https://opencode.ai/inference/go/openai/v1"},
		{"claude-haiku-5-5", APIAnthropic, "https://opencode.ai/inference/go/anthropic/v1"},
		{"gemini-4-argon", APIGemini, "https://opencode.ai/inference/go/google/v1beta"},
		{"gpt-6-luna", APIResponses, "https://opencode.ai/inference/go/openai/v1"},
	}
	for _, c := range cases {
		p, err := NewProviderSession(ProviderConfig{ID: "opencode-go", Preset: "opencode-go"}, testKey, c.model, "sess-1")
		if err != nil {
			t.Fatal(err)
		}
		if p.API() != c.api {
			t.Errorf("%s: api %s", c.model, p.API())
		}
		var ep *Endpoint
		switch x := p.(type) {
		case *OpenAIChat:
			ep = &x.Endpoint
		case *Anthropic:
			ep = &x.Endpoint
		case *Gemini:
			ep = &x.Endpoint
		case *Responses:
			ep = &x.Endpoint
		}
		if ep.BaseURL != c.base || ep.Headers["x-opencode-session"] != "sess-1" {
			t.Errorf("%s: base %s headers %v", c.model, ep.BaseURL, ep.Headers)
		}
	}
	if _, err := NewProvider(ProviderConfig{ID: "anthropic", Preset: "anthropic"}, "", "m"); !errors.Is(err, ErrNoKey) {
		t.Errorf("no key: %v", err)
	}
	// a local server needs no key and sends no auth header
	p, err := NewProvider(ProviderConfig{ID: "ollama", Preset: "ollama", BaseURL: f.URL + "/v1"}, "", "llama")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Stream(ctxT(t), userReq("llama", "x"), nil); err != nil {
		t.Fatal(err)
	}
	if h := f.req(t, 0).Header; h.Get("Authorization") != "" || h.Get("User-Agent") != UserAgent {
		t.Errorf("local headers %v", h)
	}
	ms, err := p.ListModels(ctxT(t))
	if err != nil || len(ms) != 1 || ms[0].ID != "m1" || ms[0].Context != 5 {
		t.Errorf("models %+v %v", ms, err)
	}
	// custom provider with an API override and explicit auth style
	cp, err := NewProvider(ProviderConfig{ID: "custom", Preset: "custom", BaseURL: f.URL, API: APIAnthropic}, "k", "m")
	if err != nil || cp.API() != APIAnthropic {
		t.Errorf("custom: %v %v", cp, err)
	}
	ep := Endpoint{Key: "K", Auth: AuthGoog}
	h := http.Header{}
	ep.setAuth(h, AuthBearer)
	if h.Get("x-goog-api-key") != "K" || h.Get("Authorization") != "" {
		t.Errorf("auth override %v", h)
	}
}

func TestCheckBaseURL(t *testing.T) {
	ok := []string{"http://localhost:11434/v1", "https://api.example.com/v1/", "http://192.168.1.5:8000/v1", "http://[::1]:8080", "http://box.local:1234/v1"}
	bad := []string{"", "ftp://x", "http://api.example.com/v1", "https://user:pw@x.com", "https://x.com/v1?key=1", "https://x.com/#f", "javascript:alert(1)", "http://8.8.8.8/v1"}
	for _, u := range ok {
		if _, err := CheckBaseURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range bad {
		if _, err := CheckBaseURL(u); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
}

func TestParseErrorBody(t *testing.T) {
	cases := []struct{ in, typ, msg string }{
		{`{"error":{"message":"m","type":"t"}}`, "t", "m"},
		{`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, "overloaded_error", "Overloaded"},
		{`{"error":{"code":"invalid_api_key","message":"bad"}}`, "invalid_api_key", "bad"},
		{`[{"error":{"code":403,"message":"denied","status":"PERMISSION_DENIED"}}]`, "PERMISSION_DENIED", "denied"},
		{`{"error":"plain"}`, "", "plain"},
		{`{"detail":"Not Found"}`, "", "Not Found"},
		{`{"message":"hi"}`, "", "hi"},
		{`upstream timeout`, "", "upstream timeout"},
		{`<html>x</html>`, "", ""},
	}
	for _, c := range cases {
		typ, msg := parseErrorBody([]byte(c.in))
		if typ != c.typ || msg != c.msg {
			t.Errorf("%s: got %q %q", c.in, typ, msg)
		}
	}
}
