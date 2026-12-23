package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

// LatestVersion is the newest protocol revision served (modern, stateless).
const LatestVersion = "2026-07-28"

// SupportedVersions lists every protocol revision served, newest first.
// 2026-07-28 is modern (per-request _meta); the others are legacy
// (initialize handshake).
var SupportedVersions = []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26"}

// legacyVersions are the initialize-based revisions, newest first.
var legacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

func isSupportedVersion(v string) bool {
	for _, s := range SupportedVersions {
		if s == v {
			return true
		}
	}
	return false
}

// Reserved _meta keys.
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaClientInfo         = "io.modelcontextprotocol/clientInfo"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
	metaProgressToken      = "progressToken"
)

// Implementation identifies a client or server (self-reported).
type Implementation struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// ToolAnnotations are behaviour hints (untrusted for clients).
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// Tool is one tool exposed by the Server.
type Tool struct {
	Name        string
	Title       string
	Description string
	InputSchema json.RawMessage // JSON Schema object (2020-12); must be valid JSON; empty: {"type":"object"}
	Annotations *ToolAnnotations
	Handler     func(ctx context.Context, c *Call) (*Result, error)
}

// Call is one tools/call.
type Call struct {
	Name    string
	Args    json.RawMessage // the "arguments" object; "{}" if absent
	Session *Session        // never nil
	Client  Implementation  // self-reported clientInfo (display only)
	// Progress sends notifications/progress if the request had a
	// progressToken (no-op otherwise). Goroutine-safe; rate limited to
	// 10/s per request; non-increasing values and calls after the
	// handler returned are dropped. total <= 0 means unknown.
	Progress func(progress, total float64, message string)
}

// Content is one content block of a tool result.
type Content struct {
	Type        string            `json:"type"` // text, image, resource_link, resource
	Text        string            `json:"text,omitempty"`
	Data        string            `json:"data,omitempty"` // base64 (image)
	MimeType    string            `json:"mimeType,omitempty"`
	URI         string            `json:"uri,omitempty"` // resource_link
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Size        int64             `json:"size,omitempty"`
	Resource    *ResourceContents `json:"resource,omitempty"` // embedded resource
}

// MarshalJSON emits the fields that belong to the block's type (a text
// block always carries "text", even when empty).
func (c Content) MarshalJSON() ([]byte, error) {
	switch c.Type {
	case "text":
		return json.Marshal(struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{c.Type, c.Text})
	case "image", "audio":
		return json.Marshal(struct {
			Type     string `json:"type"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		}{c.Type, c.Data, c.MimeType})
	case "resource_link":
		name := c.Name
		if name == "" {
			name = c.URI
		}
		return json.Marshal(struct {
			Type        string `json:"type"`
			URI         string `json:"uri"`
			Name        string `json:"name"`
			Description string `json:"description,omitempty"`
			MimeType    string `json:"mimeType,omitempty"`
			Size        int64  `json:"size,omitempty"`
		}{c.Type, c.URI, name, c.Description, c.MimeType, c.Size})
	case "resource":
		rc := c.Resource
		if rc == nil {
			rc = &ResourceContents{URI: c.URI}
		}
		return json.Marshal(struct {
			Type     string            `json:"type"`
			Resource *ResourceContents `json:"resource"`
		}{c.Type, rc})
	}
	type plain Content
	return json.Marshal(plain(c))
}

// Text returns a text content block.
func Text(s string) Content { return Content{Type: "text", Text: s} }

// Image returns an image content block (data is base64-encoded).
func Image(data []byte, mime string) Content {
	return Content{Type: "image", Data: base64.StdEncoding.EncodeToString(data), MimeType: mime}
}

// Link returns a resource_link content block.
func Link(uri, name, mime, desc string, size int64) Content {
	return Content{Type: "resource_link", URI: uri, Name: name, MimeType: mime, Description: desc, Size: size}
}

// Embedded returns an embedded resource content block.
func Embedded(rc ResourceContents) Content {
	return Content{Type: "resource", Resource: &rc}
}

// Result is a tool result.
type Result struct {
	Content    []Content
	Structured any // structuredContent (optional)
	IsError    bool
}

// ErrorResult returns an IsError tool result with a formatted text.
func ErrorResult(format string, args ...any) *Result {
	return &Result{Content: []Content{Text(fmt.Sprintf(format, args...))}, IsError: true}
}

// ResourceContents is the content of a resource (text or binary).
type ResourceContents struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     []byte `json:"-"` // sent base64 as "blob"; non-nil selects binary
}

// MarshalJSON encodes TextResourceContents or, if Blob is non-nil,
// BlobResourceContents.
func (rc ResourceContents) MarshalJSON() ([]byte, error) {
	if rc.Blob != nil {
		return json.Marshal(struct {
			URI      string `json:"uri"`
			MimeType string `json:"mimeType,omitempty"`
			Blob     string `json:"blob"`
		}{rc.URI, rc.MimeType, base64.StdEncoding.EncodeToString(rc.Blob)})
	}
	return json.Marshal(struct {
		URI      string `json:"uri"`
		MimeType string `json:"mimeType,omitempty"`
		Text     string `json:"text"`
	}{rc.URI, rc.MimeType, rc.Text})
}

// UnmarshalJSON decodes text or blob resource contents.
func (rc *ResourceContents) UnmarshalJSON(b []byte) error {
	var w struct {
		URI      string  `json:"uri"`
		MimeType string  `json:"mimeType"`
		Text     string  `json:"text"`
		Blob     *string `json:"blob"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*rc = ResourceContents{URI: w.URI, MimeType: w.MimeType, Text: w.Text}
	if w.Blob != nil {
		d, err := base64.StdEncoding.DecodeString(*w.Blob)
		if err != nil {
			return fmt.Errorf("mcp: invalid base64 blob: %w", err)
		}
		if d == nil {
			d = []byte{}
		}
		rc.Blob = d
	}
	return nil
}

// Resource is a static resource listed by resources/list.
type Resource struct {
	URI, Name, Title, Description, MimeType string
	Read                                    func(ctx context.Context, s *Session) ([]ResourceContents, error)
}

// ResourceReader handles resources/read for URIs not in the static list
// (e.g. browser-go://artifacts/7); return ErrResourceNotFound if unknown.
type ResourceReader func(ctx context.Context, s *Session, uri string) ([]ResourceContents, error)

// ErrResourceNotFound is returned by resource readers for unknown URIs.
var ErrResourceNotFound = errors.New("mcp: resource not found")
