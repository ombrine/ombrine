package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// JSON-RPC 2.0 and MCP error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603

	// MCP 2026-07-28 protocol errors.
	CodeHeaderMismatch                  = -32020
	CodeMissingRequiredClientCapability = -32021
	CodeUnsupportedProtocolVersion      = -32022

	// CodeResourceNotFoundLegacy is the resource-not-found code of the
	// legacy (2025-11-25 and earlier) revisions; modern requests get
	// CodeInvalidParams instead.
	CodeResourceNotFoundLegacy = -32002

	// Application-defined codes (outside the JSON-RPC reserved range).
	CodeNotApproved     = -31001 // the user denied (or did not answer) the approval prompt
	CodeUnauthorized    = -31002 // missing or wrong bearer token
	CodeForbidden       = -31003 // Origin or Host header rejected
	CodeBusy            = -31004 // too many concurrent requests / sessions
	CodeSessionNotFound = -31005 // legacy Mcp-Session-Id unknown or ended
)

const (
	maxDepth       = 64  // JSON nesting depth, checked before decoding
	maxIDBytes     = 256 // string request IDs
	maxMethodBytes = 128
)

// RPCError is a JSON-RPC error. A tool Handler returning an *RPCError
// (directly or wrapped) makes tools/call answer with this JSON-RPC error
// instead of an IsError tool result. HTTPStatus, if non-zero, is the HTTP
// status used by the Streamable HTTP transport (otherwise derived from
// Code).
type RPCError struct {
	Code       int
	Message    string
	Data       any
	HTTPStatus int
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("mcp: JSON-RPC error %d: %s", e.Code, e.Message)
}

// MarshalJSON encodes the JSON-RPC error object {code, message, data?}.
func (e *RPCError) MarshalJSON() ([]byte, error) {
	w := struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    any    `json:"data,omitempty"`
	}{e.Code, e.Message, e.Data}
	return json.Marshal(w)
}

func newError(code int, format string, args ...any) *RPCError {
	return &RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// message is one decoded, validated incoming JSON-RPC message.
type message struct {
	id       json.RawMessage // canonical encoding of the request id; nil if absent
	idKey    string          // map key for the id ("s:..." or "n:...")
	method   string
	params   json.RawMessage            // the params object, nil if absent or null
	p        map[string]json.RawMessage // params decoded one level (exact keys); nil if absent
	response bool                       // a JSON-RPC response (result/error), not a request
}

func (m *message) isRequest() bool      { return !m.response && m.id != nil }
func (m *message) isNotification() bool { return !m.response && m.id == nil }

// scanJSON reports the first non-space byte of b and fails if the
// nesting depth exceeds max. It is a cheap pre-pass so that deeply nested
// input never reaches encoding/json.
func scanJSON(b []byte, max int) (first byte, err error) {
	depth := 0
	inStr, esc := false, false
	for _, c := range b {
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		if first == 0 && !isJSONSpace(c) {
			first = c
		}
		switch c {
		case '"':
			inStr = true
		case '[', '{':
			depth++
			if depth > max {
				return first, fmt.Errorf("JSON nesting deeper than %d", max)
			}
		case ']', '}':
			depth--
		}
	}
	return first, nil
}

func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// decodeMessage parses and validates one JSON-RPC message. On error the
// returned message (if non-nil) carries the request id when it could be
// read, so the error response can echo it.
func decodeMessage(b []byte, maxBytes int) (*message, *RPCError) {
	b = bytes.TrimSpace(b)
	if maxBytes > 0 && len(b) > maxBytes {
		return nil, newError(CodeParseError, "parse error: message larger than %d bytes", maxBytes)
	}
	if len(b) == 0 {
		return nil, newError(CodeParseError, "parse error: empty message")
	}
	first, err := scanJSON(b, maxDepth)
	if err != nil {
		return nil, newError(CodeParseError, "parse error: %v", err)
	}
	if first == '[' {
		if !json.Valid(b) {
			return nil, newError(CodeParseError, "parse error: invalid JSON")
		}
		return nil, newError(CodeInvalidRequest, "invalid request: JSON-RPC batches are not supported by MCP")
	}
	if first != '{' {
		if json.Valid(b) {
			return nil, newError(CodeInvalidRequest, "invalid request: message is not a JSON object")
		}
		return nil, newError(CodeParseError, "parse error: invalid JSON")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil, newError(CodeParseError, "parse error: invalid JSON")
	}
	m := &message{}
	idRaw, hasID := obj["id"]
	if hasID {
		canon, key, err := parseID(idRaw)
		if err != nil {
			return nil, newError(CodeInvalidRequest, "invalid request: %v", err)
		}
		m.id, m.idKey = canon, key
	}
	var ver string
	if v, ok := obj["jsonrpc"]; !ok || json.Unmarshal(v, &ver) != nil || ver != "2.0" {
		return m, newError(CodeInvalidRequest, `invalid request: "jsonrpc" must be "2.0"`)
	}
	methodRaw, hasMethod := obj["method"]
	_, hasResult := obj["result"]
	_, hasError := obj["error"]
	if !hasMethod {
		if hasResult || hasError {
			if hasResult == hasError {
				return m, newError(CodeInvalidRequest, "invalid response: exactly one of result and error is required")
			}
			m.response = true
			return m, nil
		}
		return m, newError(CodeInvalidRequest, `invalid request: missing "method"`)
	}
	if hasResult || hasError {
		return m, newError(CodeInvalidRequest, `invalid request: "method" together with "result" or "error"`)
	}
	if json.Unmarshal(methodRaw, &m.method) != nil {
		return m, newError(CodeInvalidRequest, `invalid request: "method" must be a string`)
	}
	if m.method == "" || len(m.method) > maxMethodBytes {
		return m, newError(CodeInvalidRequest, "invalid request: method name empty or longer than %d bytes", maxMethodBytes)
	}
	if pr, ok := obj["params"]; ok && !bytes.Equal(pr, []byte("null")) {
		switch pr[0] {
		case '{':
			var p map[string]json.RawMessage
			if json.Unmarshal(pr, &p) != nil {
				return m, newError(CodeParseError, "parse error: invalid params")
			}
			m.params, m.p = pr, p
		case '[':
			return m, newError(CodeInvalidParams, "invalid params: params must be an object")
		default:
			return m, newError(CodeInvalidRequest, "invalid request: params must be an object")
		}
	}
	return m, nil
}

// parseID validates a JSON-RPC id (MCP: string or integer, never null)
// and returns its canonical encoding and a map key.
func parseID(raw json.RawMessage) (canon json.RawMessage, key string, err error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, "", fmt.Errorf("empty id")
	}
	switch c := raw[0]; {
	case c == '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, "", fmt.Errorf("invalid id")
		}
		if len(s) > maxIDBytes {
			return nil, "", fmt.Errorf("id longer than %d bytes", maxIDBytes)
		}
		enc, _ := json.Marshal(s)
		return enc, "s:" + s, nil
	case c == '-' || (c >= '0' && c <= '9'):
		if bytes.ContainsAny(raw, ".eE") {
			return nil, "", fmt.Errorf("id must be a string or an integer")
		}
		n, perr := strconv.ParseInt(string(raw), 10, 64)
		if perr != nil {
			return nil, "", fmt.Errorf("id must be a string or a 64-bit integer")
		}
		s := strconv.FormatInt(n, 10)
		return json.RawMessage(s), "n:" + s, nil
	case c == 'n':
		return nil, "", fmt.Errorf("id must not be null")
	}
	return nil, "", fmt.Errorf("id must be a string or an integer")
}

type wireResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// encodeResult encodes a result response. result must be valid JSON.
func encodeResult(id, result json.RawMessage) []byte {
	b, err := json.Marshal(wireResponse{JSONRPC: "2.0", ID: id, Result: result})
	if err != nil {
		return encodeError(id, newError(CodeInternalError, "internal error: result not encodable"))
	}
	return b
}

// encodeError encodes an error response; id may be nil (unknown id).
func encodeError(id json.RawMessage, e *RPCError) []byte {
	b, err := json.Marshal(wireResponse{JSONRPC: "2.0", ID: id, Error: e})
	if err != nil {
		// e.Data was not encodable: drop it.
		b, _ = json.Marshal(wireResponse{JSONRPC: "2.0", ID: id, Error: &RPCError{Code: e.Code, Message: e.Message}})
	}
	return b
}

// encodeNotification encodes a server-to-client notification.
func encodeNotification(method string, params any) ([]byte, error) {
	return json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{"2.0", method, params})
}
