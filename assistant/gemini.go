package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Google Gemini API, native generateContent (POST
// {base}/models/{model}:streamGenerateContent?alt=sse, x-goog-api-key).
// Wire format: ai.google.dev/api/generate-content (contents[] of
// {role: user|model, parts[]}, parts text / inlineData / functionCall /
// functionResponse with thoughtSignature, systemInstruction,
// tools[].functionDeclarations, each SSE event a full
// GenerateContentResponse). Thought signatures are kept on their parts
// and replayed exactly (Gemini 3+ rejects a function call turn without
// them).

// Gemini is the generateContent adapter.
type Gemini struct {
	Endpoint
}

func (g *Gemini) API() API { return APIGemini }

func (g *Gemini) auth(h http.Header) { g.setAuth(h, AuthGoog) }

// genCallPrefix marks tool call ids we made up (Gemini sent none): they
// are not echoed back.
const genCallPrefix = "gem_"

type gemPart struct {
	Text             *string          `json:"text,omitempty"`
	Thought          bool             `json:"thought,omitempty"`
	InlineData       *gemBlob         `json:"inlineData,omitempty"`
	FunctionCall     *gemFuncCall     `json:"functionCall,omitempty"`
	FunctionResponse *gemFuncResponse `json:"functionResponse,omitempty"`
	ThoughtSignature string           `json:"thoughtSignature,omitempty"`
}

type gemBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type gemFuncCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
	ID   string          `json:"id,omitempty"`
}

type gemFuncResponse struct {
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
	ID       string         `json:"id,omitempty"`
}

type gemContent struct {
	Role  string    `json:"role,omitempty"`
	Parts []gemPart `json:"parts"`
}

type gemFuncDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type gemReq struct {
	Contents          []gemContent `json:"contents"`
	SystemInstruction *gemContent  `json:"systemInstruction,omitempty"`
	Tools             []struct {
		FunctionDeclarations []gemFuncDecl `json:"functionDeclarations"`
	} `json:"tools,omitempty"`
	GenerationConfig *struct {
		MaxOutputTokens int `json:"maxOutputTokens,omitempty"`
	} `json:"generationConfig,omitempty"`
}

func strp(s string) *string { return &s }

func (g *Gemini) build(req *Request) gemReq {
	var r gemReq
	if req.System != "" {
		r.SystemInstruction = &gemContent{Parts: []gemPart{{Text: strp(req.System)}}}
	}
	if len(req.Tools) > 0 {
		var decls []gemFuncDecl
		for _, t := range req.Tools {
			decls = append(decls, gemFuncDecl{Name: t.Name, Description: t.Description, Parameters: geminiSchema(t.Schema)})
		}
		r.Tools = append(r.Tools, struct {
			FunctionDeclarations []gemFuncDecl `json:"functionDeclarations"`
		}{decls})
	}
	if req.MaxTokens > 0 {
		r.GenerationConfig = &struct {
			MaxOutputTokens int `json:"maxOutputTokens,omitempty"`
		}{req.MaxTokens}
	}
	for _, m := range req.Messages {
		var c gemContent
		sameModel := m.Model == req.Model
		if m.Role == RoleAssistant {
			c.Role = "model"
			for _, p := range m.Parts {
				sig := ""
				if sameModel {
					sig = p.Sig
				}
				switch p.Kind {
				case PartText:
					if p.Text != "" || sig != "" {
						c.Parts = append(c.Parts, gemPart{Text: strp(p.Text), ThoughtSignature: sig})
					}
				case PartToolCall:
					if p.Call == nil {
						continue
					}
					fc := &gemFuncCall{Name: p.Call.Name, Args: argsObject(p.Call.Args)}
					if !strings.HasPrefix(p.Call.ID, genCallPrefix) {
						fc.ID = p.Call.ID
					}
					c.Parts = append(c.Parts, gemPart{FunctionCall: fc, ThoughtSignature: sig})
				}
			}
		} else {
			c.Role = "user"
			var tail []gemPart
			for _, p := range m.Parts {
				switch p.Kind {
				case PartText:
					if p.Text != "" {
						c.Parts = append(c.Parts, gemPart{Text: strp(p.Text)})
					}
				case PartImage:
					if p.Image != nil {
						c.Parts = append(c.Parts, gemPart{InlineData: &gemBlob{MimeType: p.Image.MIME, Data: base64.StdEncoding.EncodeToString(p.Image.Data)}})
					}
				case PartToolResult:
					if p.Result == nil {
						continue
					}
					var b strings.Builder
					for _, x := range p.Result.Content {
						switch x.Kind {
						case PartText:
							if b.Len() > 0 {
								b.WriteString("\n")
							}
							b.WriteString(x.Text)
						case PartImage:
							if x.Image != nil {
								tail = append(tail, gemPart{Text: strp("Image returned by " + p.Result.Name + ":")},
									gemPart{InlineData: &gemBlob{MimeType: x.Image.MIME, Data: base64.StdEncoding.EncodeToString(x.Image.Data)}})
							}
						}
					}
					resp := map[string]any{"output": b.String()}
					if p.Result.IsError {
						resp = map[string]any{"error": b.String()}
					}
					fr := &gemFuncResponse{Name: p.Result.Name, Response: resp}
					if !strings.HasPrefix(p.Result.CallID, genCallPrefix) {
						fr.ID = p.Result.CallID
					}
					// function responses come first, in call order
					c.Parts = append(c.Parts, gemPart{FunctionResponse: fr})
				}
			}
			c.Parts = append(c.Parts, tail...)
		}
		if len(c.Parts) == 0 {
			continue
		}
		if n := len(r.Contents); n > 0 && r.Contents[n-1].Role == c.Role {
			r.Contents[n-1].Parts = append(r.Contents[n-1].Parts, c.Parts...)
		} else {
			r.Contents = append(r.Contents, c)
		}
	}
	return r
}

// geminiSchema converts a JSON Schema to the OpenAPI subset the
// `parameters` field takes: unknown keywords dropped, ["x","null"] types
// turned into nullable, `required` limited to declared properties, and
// no parameters at all for an object without properties.
func geminiSchema(s json.RawMessage) json.RawMessage {
	var v any
	if len(s) == 0 || json.Unmarshal(s, &v) != nil {
		return nil
	}
	out, ok := gemSchemaNode(v, 0).(map[string]any)
	if !ok {
		return nil
	}
	if props, _ := out["properties"].(map[string]any); len(props) == 0 {
		return nil
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return b
}

var gemSchemaKeys = map[string]bool{"type": true, "format": true, "title": true, "description": true, "nullable": true,
	"enum": true, "items": true, "maxItems": true, "minItems": true, "properties": true, "required": true,
	"minProperties": true, "maxProperties": true, "minimum": true, "maximum": true, "minLength": true,
	"maxLength": true, "pattern": true, "anyOf": true, "propertyOrdering": true, "default": true}

func gemSchemaNode(v any, depth int) any {
	m, ok := v.(map[string]any)
	if !ok || depth > 24 {
		return map[string]any{"type": "string"}
	}
	out := map[string]any{}
	for k, x := range m {
		if !gemSchemaKeys[k] {
			continue
		}
		switch k {
		case "type":
			switch t := x.(type) {
			case string:
				out["type"] = t
			case []any:
				for _, e := range t {
					if s, _ := e.(string); s == "null" {
						out["nullable"] = true
					} else if s != "" && out["type"] == nil {
						out["type"] = s
					}
				}
			}
		case "properties":
			pm, _ := x.(map[string]any)
			props := map[string]any{}
			for name, p := range pm {
				if len(props) >= 256 {
					break
				}
				props[name] = gemSchemaNode(p, depth+1)
			}
			out["properties"] = props
		case "items":
			out["items"] = gemSchemaNode(x, depth+1)
		case "anyOf":
			arr, _ := x.([]any)
			var alts []any
			for _, a := range arr {
				if len(alts) < 16 {
					alts = append(alts, gemSchemaNode(a, depth+1))
				}
			}
			if len(alts) > 0 {
				out["anyOf"] = alts
			}
		case "enum":
			// Gemini enums are strings
			arr, _ := x.([]any)
			var es []any
			for _, e := range arr {
				if s, ok := e.(string); ok {
					es = append(es, s)
				}
			}
			if len(es) > 0 {
				out["enum"] = es
			}
		default:
			out[k] = x
		}
	}
	if req, ok := out["required"].([]any); ok {
		props, _ := out["properties"].(map[string]any)
		var keep []any
		for _, r := range req {
			if s, _ := r.(string); s != "" && props[s] != nil {
				keep = append(keep, s)
			}
		}
		if len(keep) > 0 {
			out["required"] = keep
		} else {
			delete(out, "required")
		}
	}
	if _, ok := out["enum"]; ok {
		out["type"] = "string"
	}
	if out["type"] == nil && out["anyOf"] == nil {
		if out["properties"] != nil {
			out["type"] = "object"
		} else {
			out["type"] = "string"
		}
	}
	return out
}

// validModelPath reports whether id can be put in the URL path.
func validModelPath(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '/' || c == '@') {
			return false
		}
	}
	return !strings.Contains(id, "..")
}

// Stream implements Provider.
func (g *Gemini) Stream(ctx context.Context, req *Request, emit func(Event)) (*Response, error) {
	model := strings.TrimPrefix(req.Model, "models/")
	if !validModelPath(model) {
		return nil, fmt.Errorf("assistant: invalid model name %q", oneLineCut(model, 80))
	}
	ctx, cancel := withCallTimeout(ctx)
	defer cancel()
	u := joinURL(g.BaseURL, "models/"+(&url.URL{Path: model}).EscapedPath()+":streamGenerateContent?alt=sse")
	resp, err := g.post(ctx, u, g.build(req), g.auth, emit)
	if err != nil {
		return nil, err
	}
	return g.parse(resp, emit)
}

type gemResp struct {
	Candidates []struct {
		Content *struct {
			Parts []gemPart `json:"parts"`
		} `json:"content"`
		FinishReason  string `json:"finishReason"`
		FinishMessage string `json:"finishMessage"`
	} `json:"candidates"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata *struct {
		PromptTokenCount        int64 `json:"promptTokenCount"`
		CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
		CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
		ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	ModelVersion string          `json:"modelVersion"`
	Error        json.RawMessage `json:"error"`
}

func (g *Gemini) parse(resp *http.Response, emit func(Event)) (*Response, error) {
	lim := g.limits()
	as := newAssembler(lim, emit)
	out := &Response{Usage: Usage{Requests: 1}}
	finish := ""
	finishMsg := ""
	err := g.stream(resp, func(ev sseEvent) (bool, error) {
		if len(ev.Data) == 0 {
			return false, nil
		}
		var r gemResp
		if err := json.Unmarshal(ev.Data, &r); err != nil {
			return false, ErrMalformed
		}
		if len(r.Error) > 0 && string(r.Error) != "null" {
			typ, msg := parseErrorBody(append(append([]byte(`{"error":`), r.Error...), '}'))
			return false, &APIError{Type: oneLineCut(g.clean(typ), 60), Message: g.clean(msg), Retryable: typ == "RESOURCE_EXHAUSTED" || typ == "UNAVAILABLE"}
		}
		if r.ModelVersion != "" {
			out.Model = oneLineCut(r.ModelVersion, 100)
		}
		if u := r.UsageMetadata; u != nil {
			out.Usage.InputTokens = u.PromptTokenCount
			out.Usage.OutputTokens = u.CandidatesTokenCount + u.ThoughtsTokenCount
			out.Usage.CachedInputTokens = u.CachedContentTokenCount
		}
		if r.PromptFeedback != nil && r.PromptFeedback.BlockReason != "" && len(r.Candidates) == 0 {
			return false, &APIError{Type: "blocked", Message: "the prompt was blocked by the provider (" + oneLineCut(r.PromptFeedback.BlockReason, 40) + ")"}
		}
		if len(r.Candidates) == 0 {
			return false, nil
		}
		c := r.Candidates[0]
		if c.Content != nil {
			for _, p := range c.Content.Parts {
				switch {
				case p.FunctionCall != nil:
					id := p.FunctionCall.ID
					if id == "" {
						id = genCallPrefix + newCallID()
					}
					if len(p.ThoughtSignature) > lim.MaxArgs {
						return false, ErrTooLarge
					}
					if err := as.chargeOpaque(len(p.ThoughtSignature)); err != nil {
						return false, err
					}
					if err := as.addCall(oneLineCut(id, 100), p.FunctionCall.Name, p.FunctionCall.Args, p.ThoughtSignature); err != nil {
						return false, err
					}
				case p.Text != nil:
					if p.Thought {
						// thought summaries are not part of the answer
						if p.ThoughtSignature != "" {
							if err := as.attachSig(p.ThoughtSignature); err != nil {
								return false, err
							}
						}
						continue
					}
					if err := as.addText(*p.Text); err != nil {
						return false, err
					}
					if p.ThoughtSignature != "" {
						if err := as.attachSig(p.ThoughtSignature); err != nil {
							return false, err
						}
					}
				}
			}
		}
		if c.FinishReason != "" {
			finish, finishMsg = c.FinishReason, c.FinishMessage
		}
		return false, nil
	})
	if errors.Is(err, io.ErrUnexpectedEOF) && finish != "" {
		err = nil // the stream ends after the last chunk
	}
	if err != nil {
		return nil, err
	}
	out.Message = as.message(out.Model)
	switch finish {
	case "STOP":
		out.Stop = StopEnd
	case "MAX_TOKENS":
		out.Stop = StopMaxToken
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "LANGUAGE",
		"IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION":
		out.Stop = StopFiltered
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS", "MISSING_THOUGHT_SIGNATURE", "MALFORMED_RESPONSE":
		m := "the model's response was rejected by the provider (" + strings.ToLower(finish) + ")"
		if finishMsg != "" {
			m += ": " + g.clean(finishMsg)
		}
		return nil, &APIError{Type: strings.ToLower(finish), Message: m}
	default:
		out.Stop = StopOther
	}
	if len(out.Message.Calls()) > 0 && out.Stop != StopFiltered {
		out.Stop = StopToolUse
	}
	return out, nil
}

// attachSig puts a thought signature on the latest text part (an empty
// one if the response has none yet): it is replayed with that part.
func (a *assembler) attachSig(sig string) error {
	if len(sig) > a.lim.MaxArgs {
		return ErrTooLarge
	}
	if err := a.chargeOpaque(len(sig)); err != nil {
		return err
	}
	if a.cur >= 0 && a.cur < len(a.parts) && a.parts[a.cur].Kind == PartText {
		a.parts[a.cur].Sig = sig
		return nil
	}
	a.parts = append(a.parts, Part{Kind: PartText, Sig: sig})
	a.cur = len(a.parts) - 1
	return nil
}

// ListModels implements Provider (GET {base}/models, generateContent
// models only).
func (g *Gemini) ListModels(ctx context.Context) ([]ModelInfo, error) {
	var out []ModelInfo
	token := ""
	for page := 0; page < 5; page++ {
		var r struct {
			Models []struct {
				Name                       string   `json:"name"`
				DisplayName                string   `json:"displayName"`
				InputTokenLimit            int      `json:"inputTokenLimit"`
				SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		u := joinURL(g.BaseURL, "models?pageSize=1000")
		if token != "" {
			u += "&pageToken=" + url.QueryEscape(token)
		}
		if err := g.get(ctx, u, g.auth, &r); err != nil {
			return nil, err
		}
		for _, m := range r.Models {
			ok := len(m.SupportedGenerationMethods) == 0
			for _, s := range m.SupportedGenerationMethods {
				if s == "generateContent" {
					ok = true
				}
			}
			if id := cleanModelID(strings.TrimPrefix(m.Name, "models/")); ok && id != "" {
				out = append(out, ModelInfo{ID: id, Name: oneLineCut(m.DisplayName, 80), Context: max(0, m.InputTokenLimit)})
			}
		}
		if r.NextPageToken == "" || len(r.NextPageToken) > 1024 {
			break
		}
		token = r.NextPageToken
	}
	return capModels(out), nil
}
