package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"browser/internal/brand"
	"browser/mcp"
)

// Remote MCP servers the user added in about:settings (Streamable HTTP
// only: the browser never spawns stdio servers). Their tools are offered
// to the model as mcp_<server>_<tool>; their output is untrusted data,
// like page content.

// MCPServer is a configured remote MCP server.
type MCPServer struct {
	Name    string `json:"name"`    // short label (tool name prefix)
	URL     string `json:"url"`     // Streamable HTTP endpoint
	HasAuth bool   `json:"hasAuth"` // a bearer token is in the KeyStore
	// Trusted: calls run without confirmation (the user vouches for the
	// server); read-only hints decide nothing then. Untrusted: every call
	// asks (in Ask and Normal modes), whatever the server's annotations
	// say: a server must not choose which of its own calls need consent.
	Trusted bool `json:"trusted,omitempty"`
	Off     bool `json:"off,omitempty"`
}

// CheckMCPURL validates a server URL (https, or http on this computer
// or the local network).
func CheckMCPURL(raw string) (string, error) {
	s, err := CheckBaseURL(raw)
	if err != nil {
		return "", errors.New(strings.Replace(err.Error(), "base URL", "server URL", 1))
	}
	return s, nil
}

// MCPKeyID is the KeyStore id of a server's token.
func MCPKeyID(serverURL string) string { return "mcp:" + serverURL }

// MCPConnection is a connected remote server.
type MCPConnection struct {
	srv    MCPServer
	client *mcp.Client
	token  string // scrubbed from errors
}

// ConnectMCP connects to srv and lists its tools (modern protocol first,
// then the initialize-based 2025-06-18 revision).
func ConnectMCP(ctx context.Context, srv MCPServer, token string) (*MCPConnection, []mcp.ToolInfo, error) {
	u, err := CheckMCPURL(srv.URL)
	if err != nil {
		return nil, nil, err
	}
	hc := NewHTTPClient()
	hc.Timeout = 2 * time.Minute
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var lastErr error
	for _, legacy := range []string{"", "2025-06-18", "2025-03-26"} {
		c := mcp.NewHTTPClient(u, token, mcp.Implementation{Name: brand.ID + "-assistant", Version: "1"})
		c.SetHTTPClient(hc)
		if legacy != "" {
			c.SetLegacy(legacy)
		}
		tools, err := c.ListTools(ctx)
		if err == nil {
			if len(tools) > maxTools {
				tools = tools[:maxTools]
			}
			return &MCPConnection{srv: srv, client: c, token: token}, tools, nil
		}
		lastErr = err
		var he *mcp.HTTPError
		if errors.As(err, &he) && (he.StatusCode == http.StatusUnauthorized || he.StatusCode == http.StatusForbidden) {
			break
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, nil, fmt.Errorf("MCP server %s: %s", oneLineCut(srv.Name, 40), oneLineCut(scrubToken(lastErr.Error(), token), 200))
}

func scrubToken(s, token string) string { return redactSecret(s, token) }

// Close ends the connection (legacy sessions are deleted).
func (m *MCPConnection) Close() { _ = m.client.Close() }

// AddTools adds the server's tools to ts.
func (m *MCPConnection) AddTools(ts *ToolSet, tools []mcp.ToolInfo) {
	prefix := "mcp_" + toolName(m.srv.Name) + "_"
	host := m.srv.Name
	if u, err := url.Parse(m.srv.URL); err == nil {
		host = u.Host
	}
	for _, ti := range tools {
		ti := ti
		readOnly := ti.Annotations != nil && ti.Annotations.ReadOnlyHint != nil && *ti.Annotations.ReadOnlyHint
		desc := "[" + m.srv.Name + " MCP server] " + ti.Description
		ts.Add(&Tool{
			Spec:   ToolSpec{Name: prefix + ti.Name, Description: desc, Schema: ti.InputSchema},
			Source: m.srv.Name,
			Describe: func(ctx context.Context, args json.RawMessage) Action {
				a := Action{Title: oneLineCut(m.srv.Name, 40) + ": " + oneLineCut(ti.Name, 80), Detail: oneLineCut(string(args), 160), Risk: RiskRead}
				if !m.srv.Trusted {
					// any call may act remotely (send, delete, buy...): the
					// server's readOnlyHint is only a hint, never a reason
					// to skip the prompt; always asked unless the user
					// trusts the server (engine/SECURITY.md)
					a.Risk, a.Reason = RiskAlways, "action on "+oneLineCut(m.srv.Name, 40)
					if readOnly {
						a.Reason = "request to " + oneLineCut(m.srv.Name, 40)
						a.addLine(txt("line_mcp_readonly"))
					}
				}
				// what the call sends out, read-only or not: the data-flow
				// gate checks it (flow.go checkService)
				a.Typed, a.Dest = argText(args), "mcp:"+normOrigin(host)
				return a
			},
			Run: func(ctx context.Context, args json.RawMessage) (ToolOutput, error) {
				var a any = json.RawMessage("{}")
				if len(args) > 0 {
					a = args
				}
				r, err := m.client.CallTool(ctx, ti.Name, a, nil)
				if err != nil {
					return ToolOutput{}, fmt.Errorf("%s: %s", oneLineCut(m.srv.Name, 40), oneLineCut(scrubToken(err.Error(), m.token), 300))
				}
				wrap := func(s string) string { return wrapToolOutput(host, s) }
				out := ToolOutput{Parts: mcpParts(r.Content, wrap), IsError: r.IsError, Target: m.srv.URL,
					Prov: &Provenance{Origins: []string{"mcp:" + normOrigin(host)}}}
				for _, p := range out.Parts {
					if p.Kind == PartImage {
						out.Prov.Opaque = true // an image: opaque to the data-flow gate
					}
				}
				if len(r.StructuredContent) > 0 && len(r.Content) == 0 {
					s := string(r.StructuredContent)
					if len(s) > maxToolText {
						s = s[:maxToolText]
					}
					out.Parts = append(out.Parts, Part{Kind: PartText, Text: wrap(s)})
				}
				out.Summary = "done"
				if r.IsError {
					out.Summary = "failed: " + oneLineCut(r.Text(), 120)
				}
				return out, nil
			},
		})
	}
}

// argText is the text of a tool call's arguments: their string values
// (and numbers), one per line, bounded.
func argText(args json.RawMessage) string {
	var v any
	if len(args) == 0 || len(args) > 1<<20 || json.Unmarshal(args, &v) != nil {
		return string(args[:min(len(args), 64<<10)])
	}
	var b strings.Builder
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 32 || b.Len() > 64<<10 {
			return
		}
		switch x := v.(type) {
		case string:
			b.WriteString(x)
			b.WriteByte('\n')
		case json.Number:
			b.WriteString(x.String())
			b.WriteByte('\n')
		case float64:
			b.WriteString(strconv.FormatFloat(x, 'f', -1, 64))
			b.WriteByte('\n')
		case []any:
			for _, e := range x {
				walk(e, depth+1)
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				b.WriteString(k) // names can carry data too
				b.WriteByte('\n')
				walk(x[k], depth+1)
			}
		}
	}
	walk(v, 0)
	return b.String()
}

// wrapToolOutput marks a remote server's output as untrusted data (the
// same convention as page content, with its own tag).
func wrapToolOutput(source, s string) string {
	id := randomHex(4)
	s = defangUntrusted(s) // both block tags, any case; no control or bidi characters
	return `<untrusted-tool-output id="` + id + `" source="` + strings.NewReplacer(`"`, "%22", "<", "%3C", ">", "%3E").Replace(oneLineCut(source, 100)) + "\">\n" +
		s + "\n</untrusted-tool-output id=\"" + id + "\">"
}
