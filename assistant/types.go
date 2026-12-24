package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Role is the author of a message in the common schema.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// PartKind is the kind of one message part.
type PartKind int

const (
	PartText       PartKind = iota // Text
	PartImage                      // Image (user messages and tool results)
	PartToolCall                   // Call (assistant messages)
	PartToolResult                 // Result (user messages)
	// PartOpaque is provider state that must be replayed verbatim to the
	// same wire API (OpenAI Responses output items, reasoning items with
	// encrypted content). Other adapters ignore it.
	PartOpaque
)

// Part is one piece of a message.
type Part struct {
	Kind   PartKind
	Text   string
	Image  *Image
	Call   *ToolCall
	Result *ToolResult
	// Opaque state (PartOpaque): API is the wire API it belongs to.
	API API
	Raw json.RawMessage
	// Sig is a provider signature attached to the part (Gemini thought
	// signatures on text and function call parts), replayed as is.
	Sig string
}

// Image is an inline image (screenshots for vision-capable models).
type Image struct {
	MIME string // image/png, image/jpeg
	Data []byte
}

// ToolCall is a model's request to run a tool.
type ToolCall struct {
	ID   string          // provider call id ("" for providers without ids: one is made up)
	Name string          // tool name as sent to the model
	Args json.RawMessage // a JSON object ("{}" when none)
}

// ToolResult is the outcome of a tool call, sent back to the model.
type ToolResult struct {
	CallID  string
	Name    string
	Content []Part // PartText and PartImage only
	IsError bool
	// Prov is what the browser knows the result holds (never sent to
	// the model; the data-flow gate reads it).
	Prov *Provenance
}

// Provenance is the browser's own record of where a tool result's
// content came from, set by the code that ran the tool (not parsed from
// its text): the data-flow gate does not rely only on the untrusted
// blocks' markers, and sees images, which no text check can read.
type Provenance struct {
	// Origins of the content ("" = several or unknown: the tab list,
	// browsing data; "mcp:host" for a remote MCP server).
	Origins []string
	// Opaque: the result holds an image (a screenshot): what the model
	// saw in it is unknown to the gate, which then confirms later
	// outbound transfers conservatively (flow.go).
	Opaque bool
}

// Message is one message of a conversation.
type Message struct {
	Role  Role
	Parts []Part
	// Model is the model that wrote an assistant message (opaque parts
	// are only replayed to the same model).
	Model string
}

// Text returns the concatenated text parts of m.
func (m Message) Text() string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Kind == PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// Calls returns the tool calls of m.
func (m Message) Calls() []ToolCall {
	var out []ToolCall
	for _, p := range m.Parts {
		if p.Kind == PartToolCall && p.Call != nil {
			out = append(out, *p.Call)
		}
	}
	return out
}

// TextMessage returns a user or assistant message with one text part.
func TextMessage(role Role, text string) Message {
	return Message{Role: role, Parts: []Part{{Kind: PartText, Text: text}}}
}

// ToolSpec describes a tool to the model.
type ToolSpec struct {
	Name        string
	Description string
	Schema      json.RawMessage // JSON Schema of the arguments (an object schema)
}

// Usage counts tokens.
type Usage struct {
	InputTokens       int64
	OutputTokens      int64
	CachedInputTokens int64
	Requests          int64
	// Cost is the price the provider reported for the calls, in US
	// dollars (0: not reported; OpenRouter and some gateways report it).
	// The browser never estimates prices itself.
	Cost float64
}

// Add adds u2 to u.
func (u *Usage) Add(u2 Usage) {
	u.InputTokens += u2.InputTokens
	u.OutputTokens += u2.OutputTokens
	u.CachedInputTokens += u2.CachedInputTokens
	u.Requests += u2.Requests
	if c := u2.Cost; c > 0 && c < 1e6 {
		u.Cost += c
	}
}

// StopReason says why a model turn ended.
type StopReason string

const (
	StopEnd      StopReason = "end"      // the model finished
	StopToolUse  StopReason = "tool_use" // the model wants tool results
	StopMaxToken StopReason = "max_tokens"
	StopFiltered StopReason = "filtered" // safety / content filter / refusal
	StopOther    StopReason = "other"
)

// Request is one model call.
type Request struct {
	Model     string
	System    string
	Messages  []Message
	Tools     []ToolSpec
	MaxTokens int // output token cap (0: adapter default)
	// Reasoning effort for models that support it ("" = provider default).
	Reasoning string
}

// Response is the assembled result of a streamed model call.
type Response struct {
	Message Message
	Stop    StopReason
	Usage   Usage
	Model   string // model id reported by the endpoint, if any
}

// EventKind is the kind of a streaming event.
type EventKind int

const (
	EvText      EventKind = iota // Text: a delta of the assistant's answer
	EvToolStart                  // Name: the model started a tool call
	EvRetry                      // Wait: rate limited or overloaded, retrying after Wait
)

// Event is a streaming progress event of one model call.
type Event struct {
	Kind EventKind
	Text string
	Name string
	Wait time.Duration
	// Network: an EvRetry after a network failure (connection refused or
	// reset, timeout, DNS), not a provider answer.
	Network bool
}

// API identifies a wire protocol.
type API string

const (
	APIAnthropic API = "anthropic" // Messages API
	APIOpenAI    API = "openai"    // Chat Completions
	APIResponses API = "responses" // OpenAI Responses API
	APIGemini    API = "gemini"    // generateContent
)

// Valid reports whether a is a known API.
func (a API) Valid() bool {
	switch a {
	case APIAnthropic, APIOpenAI, APIResponses, APIGemini:
		return true
	}
	return false
}

// ModelInfo is one model a provider offers.
type ModelInfo struct {
	ID      string
	Name    string // display name ("" = ID)
	Context int    // context window in tokens (0 = unknown)
}

// Provider is a configured endpoint speaking one wire API.
type Provider interface {
	// Stream runs one model call, reporting progress through emit (may be
	// nil), and returns the assembled response. It honours ctx.
	Stream(ctx context.Context, req *Request, emit func(Event)) (*Response, error)
	// ListModels asks the endpoint for its models.
	ListModels(ctx context.Context) ([]ModelInfo, error)
	// API is the wire API.
	API() API
}

// APIError is an error reported by an endpoint (HTTP status or an error
// event in the stream). Message is cut and sanitized: it never contains
// the API key.
type APIError struct {
	Status     int    // HTTP status (0 for in-stream errors)
	Type       string // provider error type/code
	Message    string
	RetryAfter time.Duration // from Retry-After & co (0 = none)
	Retryable  bool
}

func (e *APIError) Error() string {
	var b strings.Builder
	if e.Status != 0 {
		fmt.Fprintf(&b, "HTTP %d", e.Status)
	} else {
		b.WriteString("stream error")
	}
	if e.Type != "" {
		b.WriteString(" (" + e.Type + ")")
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	return b.String()
}

// Errors of the stream parsers.
var (
	ErrTooLarge  = errors.New("assistant: response too large")
	ErrMalformed = errors.New("assistant: malformed response")
	ErrStalled   = errors.New("assistant: the endpoint stopped sending data")
	ErrNoKey     = errors.New("assistant: no API key configured for this provider")
)
