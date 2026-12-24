package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// OpenAI Responses API (POST {base}/responses, stream: true, store:
// false): newer OpenAI models and gateways that serve them (OpenCode Go).
// Wire format: developers.openai.com/api/reference/resources/responses
// (input items: messages with input_text/input_image, function_call,
// function_call_output, reasoning; events response.output_text.delta,
// response.output_item.added/done, response.completed/incomplete/failed,
// error). Stateless: every output item is kept as an opaque part and
// replayed verbatim (reasoning items carry encrypted_content).

// Responses is the Responses API adapter.
type Responses struct {
	Endpoint
	NoImages bool
}

func (o *Responses) API() API { return APIResponses }

func (o *Responses) auth(h http.Header) { o.setAuth(h, AuthBearer) }

type respTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type respReq struct {
	Model           string            `json:"model"`
	Instructions    string            `json:"instructions,omitempty"`
	Input           []json.RawMessage `json:"input"`
	Tools           []respTool        `json:"tools,omitempty"`
	Stream          bool              `json:"stream"`
	Store           bool              `json:"store"`
	MaxOutputTokens int               `json:"max_output_tokens,omitempty"`
	Reasoning       *struct {
		Effort string `json:"effort"`
	} `json:"reasoning,omitempty"`
}

func (o *Responses) content(parts []Part) []map[string]string {
	var out []map[string]string
	for _, p := range parts {
		switch p.Kind {
		case PartText:
			if p.Text != "" {
				out = append(out, map[string]string{"type": "input_text", "text": p.Text})
			}
		case PartImage:
			if p.Image == nil {
				continue
			}
			if o.NoImages {
				out = append(out, map[string]string{"type": "input_text", "text": "[image omitted: this model takes no images]"})
				continue
			}
			out = append(out, map[string]string{"type": "input_image", "image_url": dataURL(p.Image)})
		}
	}
	return out
}

func (o *Responses) build(req *Request) respReq {
	r := respReq{Model: req.Model, Instructions: req.System, Stream: true, Store: false, MaxOutputTokens: req.MaxTokens}
	if req.Reasoning != "" {
		r.Reasoning = &struct {
			Effort string `json:"effort"`
		}{req.Reasoning}
	}
	for _, t := range req.Tools {
		r.Tools = append(r.Tools, respTool{Type: "function", Name: t.Name, Description: t.Description, Parameters: schemaOrEmpty(t.Schema)})
	}
	add := func(v any) {
		if b, err := json.Marshal(v); err == nil {
			r.Input = append(r.Input, b)
		}
	}
	for _, m := range req.Messages {
		if m.Role == RoleAssistant {
			replay := false
			if m.Model == req.Model {
				for _, p := range m.Parts {
					if p.Kind == PartOpaque && p.API == APIResponses && json.Valid(p.Raw) {
						r.Input = append(r.Input, p.Raw)
						replay = true
					}
				}
			}
			if replay {
				continue
			}
			var text strings.Builder
			for _, p := range m.Parts {
				switch p.Kind {
				case PartText:
					text.WriteString(p.Text)
				case PartToolCall:
					if p.Call != nil {
						if text.Len() > 0 {
							add(map[string]string{"role": "assistant", "content": text.String()})
							text.Reset()
						}
						add(map[string]string{"type": "function_call", "call_id": p.Call.ID, "name": p.Call.Name, "arguments": string(argsObject(p.Call.Args))})
					}
				}
			}
			if text.Len() > 0 {
				add(map[string]string{"role": "assistant", "content": text.String()})
			}
			continue
		}
		var rest []Part
		for _, p := range m.Parts {
			if p.Kind == PartToolResult && p.Result != nil {
				c := o.content(p.Result.Content)
				out := map[string]any{"type": "function_call_output", "call_id": p.Result.CallID}
				onlyText := true
				for _, x := range c {
					if x["type"] != "input_text" {
						onlyText = false
					}
				}
				if onlyText {
					var b strings.Builder
					for i, x := range c {
						if i > 0 {
							b.WriteString("\n")
						}
						b.WriteString(x["text"])
					}
					s := b.String()
					if p.Result.IsError && !strings.HasPrefix(s, "Error") {
						s = "Error: " + s
					}
					if s == "" {
						s = "(no output)"
					}
					out["output"] = s
				} else {
					out["output"] = c
				}
				add(out)
				continue
			}
			rest = append(rest, p)
		}
		if c := o.content(rest); len(c) > 0 {
			add(map[string]any{"role": "user", "content": c})
		}
	}
	return r
}

// Stream implements Provider.
func (o *Responses) Stream(ctx context.Context, req *Request, emit func(Event)) (*Response, error) {
	ctx, cancel := withCallTimeout(ctx)
	defer cancel()
	resp, err := o.post(ctx, joinURL(o.BaseURL, "responses"), o.build(req), o.auth, emit)
	if err != nil {
		return nil, err
	}
	return o.parse(resp, emit)
}

type respItem struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type respEvent struct {
	Type        string          `json:"type"`
	OutputIndex int             `json:"output_index"`
	Delta       string          `json:"delta"`
	Item        json.RawMessage `json:"item"`
	Response    *struct {
		Model  string `json:"model"`
		Status string `json:"status"`
		Usage  *struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
			Details      *struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Incomplete *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	} `json:"response"`
	// error event
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
	Error   json.RawMessage `json:"error"`
}

func (o *Responses) parse(resp *http.Response, emit func(Event)) (*Response, error) {
	lim := o.limits()
	as := newAssembler(lim, emit)
	out := &Response{Usage: Usage{Requests: 1}}
	textAt := map[int]bool{} // output indexes that streamed text deltas
	announced := map[int]bool{}
	status := ""
	err := o.stream(resp, func(ev sseEvent) (bool, error) {
		if len(ev.Data) == 0 || string(ev.Data) == "[DONE]" {
			return string(ev.Data) == "[DONE]" && status != "", nil
		}
		var e respEvent
		if err := json.Unmarshal(ev.Data, &e); err != nil {
			return false, ErrMalformed
		}
		if e.Type == "" {
			e.Type = ev.Name
		}
		switch e.Type {
		case "response.output_text.delta":
			if e.OutputIndex < 0 || e.OutputIndex >= maxBlocks {
				return false, ErrMalformed // its message item would repeat the text
			}
			textAt[e.OutputIndex] = true
			return false, as.addText(e.Delta)
		case "response.output_item.added":
			var it respItem
			if json.Unmarshal(e.Item, &it) == nil && it.Type == "function_call" && it.Name != "" && emit != nil && !announced[e.OutputIndex] {
				if len(announced) < maxBlocks {
					announced[e.OutputIndex] = true
				}
				as.emitted = true
				emit(Event{Kind: EvToolStart, Name: it.Name})
			}
		case "response.output_item.done":
			if len(e.Item) == 0 || len(e.Item) > lim.MaxEvent {
				return false, ErrMalformed
			}
			var it respItem
			if err := json.Unmarshal(e.Item, &it); err != nil {
				return false, ErrMalformed
			}
			switch it.Type {
			case "message":
				if !textAt[e.OutputIndex] {
					for _, c := range it.Content {
						if c.Type == "output_text" {
							if err := as.addText(c.Text); err != nil {
								return false, err
							}
						}
					}
				}
				as.breakText()
			case "function_call":
				pc, err := as.startCall(it.CallID, it.Name)
				if err != nil {
					return false, err
				}
				pc.started = pc.started || announced[e.OutputIndex]
				if err := as.addArgs(pc, it.Arguments); err != nil {
					return false, err
				}
				as.finishCall(pc)
			}
			if it.Type == "message" || it.Type == "function_call" {
				as.addReplay(APIResponses, e.Item) // its text and arguments were counted
			} else if err := as.addOpaque(APIResponses, e.Item); err != nil {
				return false, err // reasoning and unknown items: bounded here
			}
		case "response.completed", "response.incomplete", "response.failed":
			if e.Response == nil {
				return false, ErrMalformed
			}
			out.Model = oneLineCut(e.Response.Model, 100)
			status = e.Response.Status
			if status == "" {
				status = strings.TrimPrefix(e.Type, "response.")
			}
			if u := e.Response.Usage; u != nil {
				out.Usage.InputTokens, out.Usage.OutputTokens = u.InputTokens, u.OutputTokens
				if u.Details != nil {
					out.Usage.CachedInputTokens = u.Details.CachedTokens
				}
			}
			if e.Type == "response.failed" || status == "failed" {
				ae := &APIError{Message: "the response failed"}
				if er := e.Response.Error; er != nil {
					ae.Type, ae.Message = oneLineCut(o.clean(er.Code), 60), o.clean(er.Message)
					ae.Retryable = er.Code == "server_error" || er.Code == "rate_limit_exceeded"
				}
				return false, ae
			}
			if e.Response.Incomplete != nil {
				switch e.Response.Incomplete.Reason {
				case "content_filter":
					out.Stop = StopFiltered
				default:
					out.Stop = StopMaxToken
				}
			}
			return true, nil
		case "error":
			ae := &APIError{Message: o.clean(e.Message)}
			if len(e.Code) > 0 && e.Code[0] == '"' {
				var c string
				_ = json.Unmarshal(e.Code, &c)
				ae.Type = oneLineCut(o.clean(c), 60)
			}
			if len(e.Error) > 0 && ae.Message == "" {
				t, m := parseErrorBody(append(append([]byte(`{"error":`), e.Error...), '}'))
				ae.Type, ae.Message = oneLineCut(o.clean(t), 60), o.clean(m)
			}
			if ae.Message == "" {
				ae.Message = "unknown error"
			}
			return false, ae
		}
		return false, nil
	})
	if err != nil && !(errors.Is(err, io.ErrUnexpectedEOF) && status != "") {
		return nil, err
	}
	out.Message = as.message(out.Model)
	if out.Stop == "" {
		out.Stop = StopEnd
		if len(out.Message.Calls()) > 0 {
			out.Stop = StopToolUse
		}
	}
	return out, nil
}

// ListModels implements Provider (GET {base}/models).
func (o *Responses) ListModels(ctx context.Context) ([]ModelInfo, error) {
	return listOpenAIModels(ctx, &o.Endpoint, o.auth)
}
