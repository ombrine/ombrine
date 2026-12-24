package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// OpenAI Chat Completions (POST {base}/chat/completions, stream: true):
// OpenAI, xAI, Mistral, OpenRouter, OpenCode, Gemini's OpenAI endpoint,
// Ollama, LM Studio, vLLM, llama.cpp. Wire format:
// developers.openai.com/api/reference/resources/chat (chunks with
// choices[].delta.content / tool_calls[index, id, function{name,
// arguments}], finish_reason, a usage chunk with stream_options, and
// "data: [DONE]").

// OpenAIChat is the Chat Completions adapter. The quirk flags isolate
// provider differences.
type OpenAIChat struct {
	Endpoint
	// MaxTokensField is the output cap's name: "max_completion_tokens"
	// (OpenAI), "max_tokens" (most others) or "" (not sent).
	MaxTokensField string
	// NoStreamOptions omits stream_options.include_usage (servers that
	// reject unknown fields).
	NoStreamOptions bool
	// ShortIDs rewrites tool call ids to 9 alphanumerics (Mistral).
	ShortIDs bool
	// NoImages: the model takes no image input (screenshots are
	// replaced by a note).
	NoImages bool
}

func (o *OpenAIChat) API() API { return APIOpenAI }

func (o *OpenAIChat) auth(h http.Header) { o.setAuth(h, AuthBearer) }

type oaiMsg struct {
	Role       string          `json:"role"`
	Content    any             `json:"content"` // string, []oaiPart or nil
	ToolCalls  []oaiToolCall   `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
	Reasoning  json.RawMessage `json:"reasoning_content,omitempty"`
}

type oaiPart struct {
	Type     string       `json:"type"`
	Text     string       `json:"text,omitempty"`
	ImageURL *oaiImageURL `json:"image_url,omitempty"`
}

type oaiImageURL struct {
	URL string `json:"url"`
}

type oaiToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type oaiTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

var shortIDRe = regexp.MustCompile(`^[a-zA-Z0-9]{9}$`)

// callID maps an id for the wire (stable: the same input gives the same
// output, so calls and results still match).
func (o *OpenAIChat) callID(id string) string {
	if !o.ShortIDs || shortIDRe.MatchString(id) {
		return id
	}
	h := sha256.Sum256([]byte(id))
	const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, 9)
	for i := range b {
		b[i] = alpha[int(h[i])%len(alpha)]
	}
	return string(b)
}

func dataURL(img *Image) string {
	return "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
}

// userContent converts user parts: a plain string when text only.
func (o *OpenAIChat) userContent(parts []Part) any {
	var ps []oaiPart
	text := true
	for _, p := range parts {
		switch p.Kind {
		case PartText:
			if p.Text != "" {
				ps = append(ps, oaiPart{Type: "text", Text: p.Text})
			}
		case PartImage:
			if p.Image == nil {
				continue
			}
			if o.NoImages {
				ps = append(ps, oaiPart{Type: "text", Text: "[image omitted: this model takes no images]"})
				continue
			}
			text = false
			ps = append(ps, oaiPart{Type: "image_url", ImageURL: &oaiImageURL{URL: dataURL(p.Image)}})
		}
	}
	if text {
		var b strings.Builder
		for i, p := range ps {
			if i > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(p.Text)
		}
		return b.String()
	}
	return ps
}

type oaiReq struct {
	Model         string    `json:"model"`
	Messages      []oaiMsg  `json:"messages"`
	Tools         []oaiTool `json:"tools,omitempty"`
	Stream        bool      `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options,omitempty"`
	MaxCompletionTokens int    `json:"max_completion_tokens,omitempty"`
	MaxTokens           int    `json:"max_tokens,omitempty"`
	ReasoningEffort     string `json:"reasoning_effort,omitempty"`
}

func (o *OpenAIChat) build(req *Request) oaiReq {
	r := oaiReq{Model: req.Model, Stream: true, ReasoningEffort: req.Reasoning}
	if !o.NoStreamOptions {
		r.StreamOptions = &struct {
			IncludeUsage bool `json:"include_usage"`
		}{true}
	}
	switch o.MaxTokensField {
	case "max_completion_tokens":
		r.MaxCompletionTokens = req.MaxTokens
	case "max_tokens":
		r.MaxTokens = req.MaxTokens
	}
	if req.System != "" {
		r.Messages = append(r.Messages, oaiMsg{Role: "system", Content: req.System})
	}
	for _, t := range req.Tools {
		var ot oaiTool
		ot.Type = "function"
		ot.Function.Name, ot.Function.Description, ot.Function.Parameters = t.Name, t.Description, schemaOrEmpty(t.Schema)
		r.Tools = append(r.Tools, ot)
	}
	for _, m := range req.Messages {
		if m.Role == RoleAssistant {
			am := oaiMsg{Role: "assistant"}
			var text strings.Builder
			for _, p := range m.Parts {
				switch p.Kind {
				case PartText:
					text.WriteString(p.Text)
				case PartToolCall:
					if p.Call == nil {
						continue
					}
					var tc oaiToolCall
					tc.ID, tc.Type = o.callID(p.Call.ID), "function"
					tc.Function.Name, tc.Function.Arguments = p.Call.Name, string(argsObject(p.Call.Args))
					am.ToolCalls = append(am.ToolCalls, tc)
				case PartOpaque:
					if p.API == APIOpenAI && m.Model == req.Model {
						var st struct {
							Reasoning json.RawMessage `json:"reasoning_content"`
						}
						if json.Unmarshal(p.Raw, &st) == nil && len(st.Reasoning) > 0 {
							am.Reasoning = st.Reasoning
						}
					}
				}
			}
			if text.Len() > 0 {
				am.Content = text.String()
			} else if len(am.ToolCalls) == 0 {
				am.Content = ""
			}
			r.Messages = append(r.Messages, am)
			continue
		}
		// user message: tool results become tool messages (in order),
		// their images and the user's own parts a user message after them
		var rest []Part
		for _, p := range m.Parts {
			if p.Kind == PartToolResult && p.Result != nil {
				var b strings.Builder
				for _, c := range p.Result.Content {
					switch c.Kind {
					case PartText:
						if b.Len() > 0 {
							b.WriteString("\n")
						}
						b.WriteString(c.Text)
					case PartImage:
						if c.Image != nil {
							rest = append(rest, Part{Kind: PartText, Text: "Image returned by tool call " + p.Result.Name + ":"}, c)
						}
					}
				}
				s := b.String()
				if p.Result.IsError && !strings.HasPrefix(s, "Error") {
					s = "Error: " + s
				}
				if s == "" {
					s = "(no output)"
				}
				r.Messages = append(r.Messages, oaiMsg{Role: "tool", ToolCallID: o.callID(p.Result.CallID), Content: s})
				continue
			}
			rest = append(rest, p)
		}
		if len(rest) > 0 {
			c := o.userContent(rest)
			if s, ok := c.(string); ok && s == "" {
				continue
			}
			r.Messages = append(r.Messages, oaiMsg{Role: "user", Content: c})
		}
	}
	return r
}

// Stream implements Provider.
func (o *OpenAIChat) Stream(ctx context.Context, req *Request, emit func(Event)) (*Response, error) {
	ctx, cancel := withCallTimeout(ctx)
	defer cancel()
	resp, err := o.post(ctx, joinURL(o.BaseURL, "chat/completions"), o.build(req), o.auth, emit)
	if err != nil {
		return nil, err
	}
	return o.parse(resp, emit)
}

type oaiChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Content          *string `json:"content"`
			ReasoningContent *string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
		Details          *struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		Cost *float64 `json:"cost"` // OpenRouter and some gateways: US dollars
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

func (o *OpenAIChat) parse(resp *http.Response, emit func(Event)) (*Response, error) {
	lim := o.limits()
	as := newAssembler(lim, emit)
	out := &Response{Usage: Usage{Requests: 1}}
	calls := map[int]*pendingCall{}
	last := -1
	finish := ""
	var reasoning strings.Builder
	err := o.stream(resp, func(ev sseEvent) (bool, error) {
		d := ev.Data
		if len(d) == 0 {
			return false, nil
		}
		if string(d) == "[DONE]" {
			return true, nil
		}
		var c oaiChunk
		if err := json.Unmarshal(d, &c); err != nil {
			return false, ErrMalformed
		}
		if len(c.Error) > 0 && string(c.Error) != "null" {
			typ, msg := parseErrorBody(append(append([]byte(`{"error":`), c.Error...), '}'))
			return false, &APIError{Type: oneLineCut(o.clean(typ), 60), Message: o.clean(msg)}
		}
		if c.Model != "" && out.Model == "" {
			out.Model = oneLineCut(c.Model, 100)
		}
		if c.Usage != nil {
			out.Usage.InputTokens = c.Usage.PromptTokens
			out.Usage.OutputTokens = c.Usage.CompletionTokens
			if c.Usage.Details != nil {
				out.Usage.CachedInputTokens = c.Usage.Details.CachedTokens
			}
			if c.Usage.Cost != nil && *c.Usage.Cost > 0 && *c.Usage.Cost < 1e6 {
				out.Usage.Cost = *c.Usage.Cost
			}
		}
		for _, ch := range c.Choices {
			if ch.Index != 0 {
				continue
			}
			if ch.Delta.ReasoningContent != nil {
				if reasoning.Len()+len(*ch.Delta.ReasoningContent) > lim.MaxText {
					return false, ErrTooLarge
				}
				reasoning.WriteString(*ch.Delta.ReasoningContent)
			}
			if ch.Delta.Content != nil {
				if err := as.addText(*ch.Delta.Content); err != nil {
					return false, err
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				idx := -1
				switch {
				case tc.Index != nil:
					idx = *tc.Index
				case tc.ID != "":
					// no index (some servers): an id names its call
					idx = len(calls)
					for i, pc := range calls {
						if pc.id == tc.ID {
							idx = i
						}
					}
				case last >= 0:
					idx = last
				default:
					idx = 0
				}
				if idx < 0 || idx >= lim.MaxCalls {
					return false, ErrTooLarge
				}
				pc := calls[idx]
				if pc == nil {
					var err error
					if pc, err = as.startCall(tc.ID, tc.Function.Name); err != nil {
						return false, err
					}
					calls[idx] = pc
				} else {
					if pc.id == "" {
						pc.id = tc.ID
					}
					if pc.name == "" {
						pc.name = tc.Function.Name
						as.announce(pc)
					}
				}
				last = idx
				if err := as.addArgs(pc, tc.Function.Arguments); err != nil {
					return false, err
				}
			}
			if ch.FinishReason != nil && *ch.FinishReason != "" {
				finish = *ch.FinishReason
			}
		}
		return false, nil
	})
	if err != nil && !(errors.Is(err, io.ErrUnexpectedEOF) && finish != "") {
		return nil, err
	}
	if reasoning.Len() > 0 {
		raw, _ := json.Marshal(map[string]string{"reasoning_content": reasoning.String()})
		if err := as.addOpaque(APIOpenAI, raw); err != nil {
			return nil, err
		}
	}
	idxs := make([]int, 0, len(calls))
	for i := range calls {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	for _, i := range idxs {
		if pc := calls[i]; pc.name != "" {
			as.finishCall(pc)
		}
	}
	out.Message = as.message(out.Model)
	switch finish {
	case "stop", "":
		out.Stop = StopEnd
	case "tool_calls", "function_call":
		out.Stop = StopToolUse
	case "length":
		out.Stop = StopMaxToken
	case "content_filter":
		out.Stop = StopFiltered
	case "error":
		return nil, &APIError{Message: "the provider ended the response with an error"}
	default:
		out.Stop = StopOther
	}
	if len(out.Message.Calls()) > 0 && out.Stop != StopMaxToken {
		out.Stop = StopToolUse
	}
	return out, nil
}

// ListModels implements Provider (GET {base}/models).
func (o *OpenAIChat) ListModels(ctx context.Context) ([]ModelInfo, error) {
	return listOpenAIModels(ctx, &o.Endpoint, o.auth)
}

func listOpenAIModels(ctx context.Context, e *Endpoint, auth func(http.Header)) ([]ModelInfo, error) {
	var r struct {
		Data []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			ContextLength int    `json:"context_length"`
			Type          string `json:"type"` // OpenCode, LM Studio: "chat", "embedding", "llm", "vlm"
			Capabilities  struct {
				Tools *bool `json:"tools"`
			} `json:"capabilities"`
			Architecture struct {
				Output []string `json:"output_modalities"` // OpenRouter
			} `json:"architecture"`
		} `json:"data"`
	}
	if err := e.get(ctx, joinURL(e.BaseURL, "models"), auth, &r); err != nil {
		return nil, err
	}
	var out []ModelInfo
	for _, m := range r.Data {
		if !chatModel(m.ID, m.Type, m.Architecture.Output) {
			continue
		}
		if id := cleanModelID(m.ID); id != "" {
			out = append(out, ModelInfo{ID: id, Name: oneLineCut(m.Name, 80), Context: max(0, m.ContextLength)})
		}
	}
	return capModels(out), nil
}

var nonChatModelRe = regexp.MustCompile(`(?i)(^|[-_/.])(embed|embedding|embeddings|rerank|reranker|moderation|whisper|tts|transcribe|dall-e|image-gen|text-to-speech|speech)([-_/.0-9]|$)`)

// chatModel reports whether a listed model can chat: the API's type when
// it gives one, else not an embedding, speech, image or moderation model
// by its name.
func chatModel(id, typ string, output []string) bool {
	switch strings.ToLower(typ) {
	case "chat", "llm", "vlm", "language", "text", "completion", "":
	default:
		return false // "embedding", "embeddings", "image", "audio", "rerank", ...
	}
	if len(output) > 0 {
		text := false
		for _, o := range output {
			text = text || o == "text"
		}
		if !text {
			return false
		}
	}
	return !nonChatModelRe.MatchString(id)
}
