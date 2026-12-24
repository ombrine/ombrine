package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Anthropic Messages API (POST {base}/messages, stream: true).
// Wire format: platform.claude.com/docs (streaming: message_start,
// content_block_start/delta/stop, message_delta, message_stop, ping,
// error; deltas text_delta, input_json_delta, thinking_delta,
// signature_delta).

// AnthropicVersion is the anthropic-version header.
const AnthropicVersion = "2023-06-01"

// Anthropic is the Messages API adapter.
type Anthropic struct {
	Endpoint
	// NoCache disables prompt caching breakpoints.
	NoCache bool
}

func (a *Anthropic) API() API { return APIAnthropic }

func (a *Anthropic) auth(h http.Header) {
	a.setAuth(h, AuthXAPI)
	h.Set("anthropic-version", AnthropicVersion)
}

type antBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Source    *antSource      `json:"source,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   []antBlock      `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Cache     *antCache       `json:"cache_control,omitempty"`
}

type antSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type antCache struct {
	Type string `json:"type"`
}

type antMsg struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

type antTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
	Cache       *antCache       `json:"cache_control,omitempty"`
}

type antReq struct {
	Model     string     `json:"model"`
	MaxTokens int        `json:"max_tokens"`
	System    []antBlock `json:"system,omitempty"`
	Messages  []antMsg   `json:"messages"`
	Tools     []antTool  `json:"tools,omitempty"`
	Stream    bool       `json:"stream"`
}

func antContent(parts []Part) []antBlock {
	var out []antBlock
	for _, p := range parts {
		switch p.Kind {
		case PartText:
			if strings.TrimSpace(p.Text) != "" {
				out = append(out, antBlock{Type: "text", Text: p.Text})
			}
		case PartImage:
			if p.Image != nil {
				out = append(out, antBlock{Type: "image", Source: &antSource{Type: "base64", MediaType: p.Image.MIME, Data: base64.StdEncoding.EncodeToString(p.Image.Data)}})
			}
		}
	}
	return out
}

// build converts the request to the wire format.
func (a *Anthropic) build(req *Request) antReq {
	r := antReq{Model: req.Model, MaxTokens: req.MaxTokens, Stream: true}
	if r.MaxTokens <= 0 {
		r.MaxTokens = 8192
	}
	cache := func() *antCache {
		if a.NoCache {
			return nil
		}
		return &antCache{Type: "ephemeral"}
	}
	if req.System != "" {
		r.System = []antBlock{{Type: "text", Text: req.System, Cache: cache()}}
	}
	for i, t := range req.Tools {
		at := antTool{Name: t.Name, Description: t.Description, InputSchema: schemaOrEmpty(t.Schema)}
		if i == len(req.Tools)-1 {
			at.Cache = cache()
		}
		r.Tools = append(r.Tools, at)
	}
	for _, m := range req.Messages {
		var blocks []json.RawMessage
		add := func(v any) {
			if b, err := json.Marshal(v); err == nil {
				blocks = append(blocks, b)
			}
		}
		for _, p := range m.Parts {
			switch p.Kind {
			case PartText:
				if strings.TrimSpace(p.Text) != "" {
					add(antBlock{Type: "text", Text: p.Text})
				}
			case PartImage:
				for _, b := range antContent([]Part{p}) {
					add(b)
				}
			case PartToolCall:
				if m.Role == RoleAssistant && p.Call != nil {
					add(antBlock{Type: "tool_use", ID: p.Call.ID, Name: p.Call.Name, Input: argsObject(p.Call.Args)})
				}
			case PartToolResult:
				if p.Result != nil {
					c := antContent(p.Result.Content)
					if len(c) == 0 {
						c = []antBlock{{Type: "text", Text: "(no output)"}}
					}
					add(antBlock{Type: "tool_result", ToolUseID: p.Result.CallID, Content: c, IsError: p.Result.IsError})
				}
			case PartOpaque:
				if p.API == APIAnthropic && m.Model == req.Model && json.Valid(p.Raw) {
					blocks = append(blocks, p.Raw) // thinking blocks with signatures
				}
			}
		}
		if len(blocks) == 0 {
			continue
		}
		role := "user"
		if m.Role == RoleAssistant {
			role = "assistant"
		}
		if n := len(r.Messages); n > 0 && r.Messages[n-1].Role == role {
			r.Messages[n-1].Content = append(r.Messages[n-1].Content, blocks...)
		} else {
			r.Messages = append(r.Messages, antMsg{Role: role, Content: blocks})
		}
	}
	return r
}

func schemaOrEmpty(s json.RawMessage) json.RawMessage {
	if len(s) == 0 || !json.Valid(s) {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return s
}

// Stream implements Provider.
func (a *Anthropic) Stream(ctx context.Context, req *Request, emit func(Event)) (*Response, error) {
	ctx, cancel := withCallTimeout(ctx)
	defer cancel()
	resp, err := a.post(ctx, joinURL(a.BaseURL, "messages"), a.build(req), a.auth, emit)
	if err != nil {
		return nil, err
	}
	return a.parse(resp, emit)
}

type antEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Model string   `json:"model"`
		Usage antUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Text string `json:"text"`
		Data string `json:"data"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *antUsage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type antUsage struct {
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
}

// antOpen is a content block being streamed.
type antOpen struct {
	kind     string // text, tool_use, thinking, redacted_thinking, other
	call     *pendingCall
	thinking strings.Builder
	sig      strings.Builder
	data     string
}

const maxBlocks = 512

func (a *Anthropic) parse(resp *http.Response, emit func(Event)) (*Response, error) {
	lim := a.limits()
	as := newAssembler(lim, emit)
	out := &Response{Usage: Usage{Requests: 1}}
	open := map[int]*antOpen{}
	stop := ""
	var u antUsage
	finished := false
	err := a.stream(resp, func(ev sseEvent) (bool, error) {
		var e antEvent
		if err := json.Unmarshal(ev.Data, &e); err != nil {
			return false, ErrMalformed
		}
		if e.Type == "" {
			e.Type = ev.Name
		}
		switch e.Type {
		case "message_start":
			if e.Message != nil {
				out.Model = oneLineCut(e.Message.Model, 100)
				u = e.Message.Usage
			}
		case "content_block_start":
			if e.Index < 0 || e.Index >= maxBlocks || e.ContentBlock == nil {
				return false, ErrMalformed
			}
			b := &antOpen{kind: e.ContentBlock.Type}
			switch b.kind {
			case "text":
				as.breakText()
				if err := as.addText(e.ContentBlock.Text); err != nil {
					return false, err
				}
			case "tool_use":
				pc, err := as.startCall(e.ContentBlock.ID, e.ContentBlock.Name)
				if err != nil {
					return false, err
				}
				b.call = pc
			case "thinking":
				if len(e.ContentBlock.Text) > lim.MaxText {
					return false, ErrTooLarge
				}
				b.thinking.WriteString(e.ContentBlock.Text)
			case "redacted_thinking":
				if len(e.ContentBlock.Data) > lim.MaxArgs {
					return false, ErrTooLarge
				}
				b.data = e.ContentBlock.Data
			}
			open[e.Index] = b
		case "content_block_delta":
			b := open[e.Index]
			if b == nil || e.Delta == nil {
				return false, nil // unknown block: ignore (forward compatibility)
			}
			switch e.Delta.Type {
			case "text_delta":
				if b.kind == "text" {
					if err := as.addText(e.Delta.Text); err != nil {
						return false, err
					}
				}
			case "input_json_delta":
				if b.call != nil {
					if err := as.addArgs(b.call, e.Delta.PartialJSON); err != nil {
						return false, err
					}
				}
			case "thinking_delta":
				if b.thinking.Len()+len(e.Delta.Thinking) > lim.MaxText {
					return false, ErrTooLarge
				}
				b.thinking.WriteString(e.Delta.Thinking)
			case "signature_delta":
				if b.sig.Len()+len(e.Delta.Signature) > lim.MaxArgs {
					return false, ErrTooLarge
				}
				b.sig.WriteString(e.Delta.Signature)
			}
		case "content_block_stop":
			b := open[e.Index]
			delete(open, e.Index)
			if b == nil {
				return false, nil
			}
			switch b.kind {
			case "tool_use":
				as.finishCall(b.call)
			case "thinking":
				raw, _ := json.Marshal(map[string]string{"type": "thinking", "thinking": b.thinking.String(), "signature": b.sig.String()})
				if err := as.addOpaque(APIAnthropic, raw); err != nil {
					return false, err
				}
			case "redacted_thinking":
				raw, _ := json.Marshal(map[string]string{"type": "redacted_thinking", "data": b.data})
				if err := as.addOpaque(APIAnthropic, raw); err != nil {
					return false, err
				}
			}
		case "message_delta":
			if e.Delta != nil && e.Delta.StopReason != "" {
				stop = e.Delta.StopReason
			}
			if e.Usage != nil {
				if e.Usage.OutputTokens > 0 {
					u.OutputTokens = e.Usage.OutputTokens
				}
				if e.Usage.InputTokens > 0 {
					u.InputTokens = e.Usage.InputTokens
				}
				if e.Usage.CacheReadTokens > 0 {
					u.CacheReadTokens = e.Usage.CacheReadTokens
				}
			}
		case "message_stop":
			finished = true
			// a tool_use block left open (strict tools) is complete now
			for i := 0; i < maxBlocks && len(open) > 0; i++ {
				if b := open[i]; b != nil {
					delete(open, i)
					if b.call != nil && stop == "tool_use" {
						as.finishCall(b.call)
					}
				}
			}
			return true, nil
		case "error":
			ae := &APIError{Message: "unknown error"}
			if e.Error != nil {
				ae.Type, ae.Message = oneLineCut(a.clean(e.Error.Type), 60), a.clean(e.Error.Message)
				ae.Retryable = e.Error.Type == "overloaded_error" || e.Error.Type == "api_error" || e.Error.Type == "rate_limit_error"
			}
			return false, ae
		}
		return false, nil
	})
	if err != nil && !(errors.Is(err, io.ErrUnexpectedEOF) && stop != "" && !finished) {
		return nil, err
	}
	// unterminated tool calls (open tool_use without stop) are dropped
	out.Message = as.message(out.Model)
	out.Usage.InputTokens = u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens
	out.Usage.CachedInputTokens = u.CacheReadTokens
	out.Usage.OutputTokens = u.OutputTokens
	switch stop {
	case "end_turn", "stop_sequence", "pause_turn":
		out.Stop = StopEnd
	case "tool_use":
		out.Stop = StopToolUse
	case "max_tokens", "model_context_window_exceeded":
		out.Stop = StopMaxToken
	case "refusal":
		out.Stop = StopFiltered
	default:
		out.Stop = StopOther
	}
	if out.Stop != StopToolUse && len(out.Message.Calls()) > 0 {
		out.Stop = StopToolUse
	}
	return out, nil
}

// ListModels implements Provider (GET {base}/models).
func (a *Anthropic) ListModels(ctx context.Context) ([]ModelInfo, error) {
	var r struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := a.get(ctx, joinURL(a.BaseURL, "models?limit=1000"), a.auth, &r); err != nil {
		return nil, err
	}
	var out []ModelInfo
	for _, m := range r.Data {
		if id := cleanModelID(m.ID); id != "" {
			out = append(out, ModelInfo{ID: id, Name: oneLineCut(m.DisplayName, 80)})
		}
	}
	return capModels(out), nil
}
