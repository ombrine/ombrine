package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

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
	// Trusted: calls run without confirmation even when the server does
	// not mark a tool read-only (the user vouches for it).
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
		c := mcp.NewHTTPClient(u, token, mcp.Implementation{Name: "browser-go-assistant", Version: "1"})
		c.SetHTTPClient(hc)
		if legacy != "" {
			c.SetLegacy(legacy)
		}
		tools, err := c.ListTools(ctx)
		if err == nil {
			if len(tools) > maxTools {
				tools = tools[:maxTools]
			}
			return &MCPConnection{srv: srv, client: c}, tools, nil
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
	return nil, nil, fmt.Errorf("MCP server %s: %s", oneLineCut(srv.Name, 40), scrubToken(oneLineCut(lastErr.Error(), 200), token))
}

func scrubToken(s, token string) string {
	if len(token) >= 4 {
		s = strings.ReplaceAll(s, token, "[redacted]")
	}
	return s
}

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
				a := Action{Title: oneLineCut(m.srv.Name, 40) + ": " + oneLineCut(ti.Name, 80), Detail: oneLineCut(string(args), 160), Risk: RiskAct}
				if readOnly || m.srv.Trusted {
					a.Risk = RiskRead
				}
				return a
			},
			Run: func(ctx context.Context, args json.RawMessage) (ToolOutput, error) {
				var a any = json.RawMessage("{}")
				if len(args) > 0 {
					a = args
				}
				r, err := m.client.CallTool(ctx, ti.Name, a, nil)
				if err != nil {
					return ToolOutput{}, fmt.Errorf("%s: %s", oneLineCut(m.srv.Name, 40), oneLineCut(err.Error(), 300))
				}
				wrap := func(s string) string { return wrapToolOutput(host, s) }
				out := ToolOutput{Parts: mcpParts(r.Content, wrap), IsError: r.IsError, Target: m.srv.URL}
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

// wrapToolOutput marks a remote server's output as untrusted data (the
// same convention as page content, with its own tag).
func wrapToolOutput(source, s string) string {
	id := randomHex(4)
	s = strings.ReplaceAll(s, "untrusted-tool-output", "untrusted_tool_output")
	return `<untrusted-tool-output id="` + id + `" source="` + strings.NewReplacer(`"`, "%22", "<", "%3C", ">", "%3E").Replace(oneLineCut(source, 100)) + "\">\n" +
		s + "\n</untrusted-tool-output id=\"" + id + "\">"
}
