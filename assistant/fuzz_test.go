package assistant

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Fuzz targets: a hostile endpoint controls every byte of a response
// body; parsing must never panic or hang, and must stay within limits.

// fuzzLimits are small so the fuzzer reaches every cap.
var fuzzLimits = Limits{MaxLine: 4096, MaxEvent: 8192, MaxStream: 1 << 16, MaxEvents: 2000, Idle: 0,
	MaxText: 4096, MaxArgs: 2048, MaxCalls: 8, MaxError: 1024, MaxBody: 1 << 16}

func fuzzResp(b []byte) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b)), Header: http.Header{}}
}

func checkResponse(t *testing.T, r *Response) {
	if r == nil {
		return
	}
	if len(r.Message.Text()) > fuzzLimits.MaxText {
		t.Fatalf("text over the cap: %d", len(r.Message.Text()))
	}
	calls := r.Message.Calls()
	if len(calls) > fuzzLimits.MaxCalls {
		t.Fatalf("%d calls over the cap", len(calls))
	}
	for _, c := range calls {
		if !json.Valid(c.Args) || c.Args[0] != '{' {
			t.Fatalf("call args not an object: %q", c.Args)
		}
		if c.ID == "" {
			t.Fatal("call without id")
		}
	}
}

func FuzzSSE(f *testing.F) {
	for _, s := range []string{"data: a\n\n", "event: x\r\ndata: b\r\n\r\n", "data: a\r\rdata: b", ": c\n\ndata:\ndata: z\n\n", "data: " + strings.Repeat("x", 5000)} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		r := newSSEReader(io.NopCloser(bytes.NewReader(b)), fuzzLimits)
		defer r.close()
		for i := 0; i < 10000; i++ {
			ev, err := r.next()
			if err != nil {
				return
			}
			if len(ev.Data) > fuzzLimits.MaxEvent {
				t.Fatalf("event of %d bytes", len(ev.Data))
			}
		}
		t.Fatal("too many events")
	})
}

func addStreams(f *testing.F, streams ...[]string) {
	for _, evs := range streams {
		f.Add([]byte(strings.Join(evs, "\n\n") + "\n\n"))
	}
}

func FuzzAnthropicStream(f *testing.F) {
	addStreams(f, anthropicToolStream(),
		named("error", `{"type":"error","error":{"type":"overloaded_error","message":"x"}}`),
		named("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
			"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"s"}}`,
			"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`))
	p := &Anthropic{Endpoint: Endpoint{Key: "k", Limits: fuzzLimits}}
	f.Fuzz(func(t *testing.T, b []byte) {
		r, _ := p.parse(fuzzResp(b), func(Event) {})
		checkResponse(t, r)
	})
}

func FuzzOpenAIStream(f *testing.F) {
	addStreams(f,
		data(`{"choices":[{"index":0,"delta":{"content":"hi","tool_calls":[{"index":0,"id":"a","function":{"name":"t","arguments":"{\"x\""}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]},"finish_reason":"tool_calls"}]}`, "[DONE]"),
		data(`{"error":{"message":"m"}}`),
		data(`{"choices":[{"index":0,"delta":{"tool_calls":[{"id":"x","function":{"name":"n"}}]}}],"usage":{"prompt_tokens":1}}`))
	p := &OpenAIChat{Endpoint: Endpoint{Key: "k", Limits: fuzzLimits}}
	f.Fuzz(func(t *testing.T, b []byte) {
		r, _ := p.parse(fuzzResp(b), func(Event) {})
		checkResponse(t, r)
	})
}

func FuzzResponsesStream(f *testing.F) {
	addStreams(f,
		data(`{"type":"response.output_text.delta","output_index":0,"delta":"x"}`,
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","call_id":"c","name":"n","arguments":"{}"}}`,
			`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1}}}`),
		data(`{"type":"response.failed","response":{"error":{"code":"server_error","message":"x"}}}`),
		data(`{"type":"error","code":"x","message":"y"}`))
	p := &Responses{Endpoint: Endpoint{Key: "k", Limits: fuzzLimits}}
	f.Fuzz(func(t *testing.T, b []byte) {
		r, _ := p.parse(fuzzResp(b), func(Event) {})
		checkResponse(t, r)
	})
}

func FuzzGeminiStream(f *testing.F) {
	addStreams(f,
		data(`{"candidates":[{"content":{"parts":[{"text":"a","thoughtSignature":"s"},{"functionCall":{"name":"f","args":{"a":1}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3}}`),
		data(`{"promptFeedback":{"blockReason":"SAFETY"}}`),
		data(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"x"}}`))
	p := &Gemini{Endpoint: Endpoint{Key: "k", Limits: fuzzLimits}}
	f.Fuzz(func(t *testing.T, b []byte) {
		r, _ := p.parse(fuzzResp(b), func(Event) {})
		checkResponse(t, r)
	})
}

func FuzzParseErrorBody(f *testing.F) {
	for _, s := range []string{`{"error":{"message":"m","type":"t"}}`, `[{"error":{"status":"X"}}]`, `{"detail":[1,2]}`, `{"error":"s"}`, "plain", `<html>`} {
		f.Add([]byte(s))
	}
	e := &Endpoint{Key: "secret-key"}
	f.Fuzz(func(t *testing.T, b []byte) {
		typ, msg := parseErrorBody(b)
		msg = e.clean(msg)
		if strings.Contains(msg, "secret-key") {
			t.Fatal("key in cleaned message")
		}
		_ = typ
		if strings.ContainsAny(msg, "\n\r\x00") {
			t.Fatalf("control characters in message %q", msg)
		}
	})
}

func FuzzGeminiSchema(f *testing.F) {
	for _, s := range []string{`{"type":"object","properties":{"a":{"type":["string","null"]}},"required":["a","b"],"additionalProperties":false}`,
		`{"anyOf":[{"type":"string"},{"items":{"items":{}}}]}`, `{"properties":{"x":{"enum":[1,"a",null]}}}`, `[]`, `null`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		out := geminiSchema(b)
		if out != nil && !json.Valid(out) {
			t.Fatalf("invalid output %q", out)
		}
		if bytes.Contains(out, []byte(`"additionalProperties"`)) || bytes.Contains(out, []byte(`"$schema"`)) {
			t.Fatalf("unsupported keyword kept: %s", out)
		}
	})
}

func FuzzTrimHistory(f *testing.F) {
	f.Add([]byte("uatrUATr"), 100)
	f.Add([]byte("utututututu"), 5)
	f.Fuzz(func(t *testing.T, shape []byte, budget int) {
		if len(shape) > 200 {
			shape = shape[:200]
		}
		var msgs []Message
		id := 0
		for _, c := range shape {
			switch c % 4 {
			case 0:
				msgs = append(msgs, TextMessage(RoleUser, strings.Repeat("q", int(c)*10)))
			case 1:
				msgs = append(msgs, TextMessage(RoleAssistant, strings.Repeat("a", int(c)*10)))
			case 2:
				id++
				call := ToolCall{ID: itoa(id), Name: "t", Args: json.RawMessage(`{}`)}
				msgs = append(msgs, Message{Role: RoleAssistant, Parts: []Part{{Kind: PartToolCall, Call: &call}}},
					Message{Role: RoleUser, Parts: []Part{{Kind: PartToolResult, Result: &ToolResult{CallID: call.ID, Content: []Part{{Kind: PartText, Text: strings.Repeat("r", int(c)*20)}, {Kind: PartImage, Image: &Image{}}}}}}})
			case 3:
				msgs = append(msgs, Message{Role: RoleUser, Parts: []Part{{Kind: PartImage, Image: &Image{}}}})
			}
		}
		start := time.Now()
		out, _ := trimHistory(msgs, budget)
		if time.Since(start) > 2*time.Second {
			t.Fatal("slow trim")
		}
		if len(out) > len(msgs) {
			t.Fatal("trim grew the history")
		}
		// a trimmed history never starts in the middle of a tool exchange
		if len(out) < len(msgs) && len(out) > 0 && !isUserTurn(out[0]) {
			t.Fatalf("trimmed history starts with %+v", out[0])
		}
	})
}
