package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"browser/mcp"
)

// Risk classifies what a tool call may do.
type Risk int

const (
	// RiskRead: the call only reads (snapshots, text, screenshots).
	RiskRead Risk = iota
	// RiskAct: the call acts on a page (click, type, navigate, scroll a
	// page's state...): confirmed while "ask before acting" is on.
	RiskAct
	// RiskAlways: consequential (form submission, purchase, download,
	// upload, script evaluation, unknown tools of remote servers that
	// declare side effects): always confirmed.
	RiskAlways
)

func (r Risk) String() string {
	switch r {
	case RiskAct:
		return "act"
	case RiskAlways:
		return "consequential"
	}
	return "read"
}

// Action describes a tool call for the user: the inline log in the
// panel and the confirmation prompt.
type Action struct {
	Tool   string // tool name
	Source string // "browser" or the MCP server's name
	Title  string // what it does, e.g. `Click “Place order” (button)`
	Detail string // extra line (typed text length, URL, ...)
	Reason string // why it always asks: "form submission", "purchase", ...
	Risk   Risk
}

// ToolOutput is what a tool returns.
type ToolOutput struct {
	Parts   []Part // text and images for the model
	IsError bool
	// Summary is a one-line result for the panel ("ok", "3 matches").
	Summary string
	// Target is the tab URL the call acted on (shown inline).
	Target string
}

// Tool is a tool the model may call.
type Tool struct {
	Spec   ToolSpec
	Source string
	// Describe classifies and describes a call (nil: RiskRead, Spec.Name).
	// It may inspect the page (ctx bounds that).
	Describe func(ctx context.Context, args json.RawMessage) Action
	Run      func(ctx context.Context, args json.RawMessage) (ToolOutput, error)
}

// describe returns the call's action.
func (t *Tool) describe(ctx context.Context, args json.RawMessage) Action {
	if t.Describe == nil {
		return Action{Tool: t.Spec.Name, Source: t.Source, Title: t.Spec.Name, Risk: RiskRead}
	}
	a := t.Describe(ctx, args)
	a.Tool, a.Source = t.Spec.Name, t.Source
	return a
}

// ToolSet is the set of tools of one assistant run. Goroutine-safe.
type ToolSet struct {
	mu    sync.Mutex
	order []string
	tools map[string]*Tool
}

// NewToolSet returns an empty set.
func NewToolSet() *ToolSet { return &ToolSet{tools: map[string]*Tool{}} }

const maxTools = 256

// Add adds t under a name every API accepts ([A-Za-z0-9_-], at most 64
// bytes, unique). It returns the name used ("" if the set is full).
func (s *ToolSet) Add(t *Tool) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.order) >= maxTools {
		return ""
	}
	name := toolName(t.Spec.Name)
	base := name
	for i := 2; s.tools[name] != nil; i++ {
		suf := fmt.Sprintf("_%d", i)
		if len(base)+len(suf) > 64 {
			base = base[:64-len(suf)]
		}
		name = base + suf
	}
	t.Spec.Name = name
	t.Spec.Description = cutRunes(sanitizeDesc(t.Spec.Description), 2000)
	if len(t.Spec.Schema) == 0 || !json.Valid(t.Spec.Schema) || len(t.Spec.Schema) > 64<<10 {
		t.Spec.Schema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	s.tools[name] = t
	s.order = append(s.order, name)
	return name
}

// Get returns the tool named name.
func (s *ToolSet) Get(name string) *Tool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tools[name]
}

// Specs returns the tool specs in order.
func (s *ToolSet) Specs() []ToolSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ToolSpec, 0, len(s.order))
	for _, n := range s.order {
		out = append(out, s.tools[n].Spec)
	}
	return out
}

// Len is the number of tools.
func (s *ToolSet) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.order)
}

// toolName maps a name to [A-Za-z0-9_-]{1,64}.
func toolName(n string) string {
	var b strings.Builder
	for _, c := range n {
		if b.Len() >= 64 {
			break
		}
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
			b.WriteRune(c)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "tool"
	}
	return b.String()
}

func sanitizeDesc(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' || !isBidiOrControl(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func cutRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := 0
	for j := range s {
		if i == n {
			return s[:j] + "…"
		}
		i++
	}
	return s
}

// Result limits of tool outputs sent to the model.
const (
	maxToolText  = 200000  // characters of text per call
	maxToolImage = 5 << 20 // decoded image bytes
)

// mcpParts converts MCP content to message parts (text cut, images
// decoded with a size cap, links and resources described).
func mcpParts(cs []mcp.Content, wrap func(string) string) []Part {
	var out []Part
	total := 0
	addText := func(s string) {
		if total >= maxToolText {
			return
		}
		if total+len(s) > maxToolText {
			s = cutRunes(s[:maxToolText-total], maxToolText) + "\n[output cut]"
		}
		total += len(s)
		if wrap != nil {
			s = wrap(s)
		}
		out = append(out, Part{Kind: PartText, Text: s})
	}
	for _, c := range cs {
		switch c.Type {
		case "text":
			addText(c.Text)
		case "image":
			if len(c.Data) > maxToolImage*4/3+8 {
				addText("[image too large, omitted]")
				continue
			}
			data, err := base64.StdEncoding.DecodeString(c.Data)
			mime := c.MimeType
			if err != nil || !(mime == "image/png" || mime == "image/jpeg" || mime == "image/webp" || mime == "image/gif") {
				addText("[unsupported image omitted]")
				continue
			}
			out = append(out, Part{Kind: PartImage, Image: &Image{MIME: mime, Data: data}})
		case "resource_link":
			addText(fmt.Sprintf("[resource %s: %s]", oneLineCut(c.Name, 100), oneLineCut(c.URI, 300)))
		case "resource":
			if c.Resource != nil && c.Resource.Text != "" {
				addText(c.Resource.Text)
			} else {
				addText("[binary resource omitted]")
			}
		}
	}
	return out
}
