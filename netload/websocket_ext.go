package netload

import "strings"

// RFC 7692 permessage-deflate extension negotiation.

// WebSocketDeflate holds the negotiated RFC 7692 permessage-deflate
// parameters for a WebSocket connection.
type WebSocketDeflate struct {
	Enabled                 bool
	ServerNoContextTakeover bool
	ClientNoContextTakeover bool
	ServerMaxWindowBits     int // 8..15 (15 when omitted by server)
	ClientMaxWindowBits     int // 8..15 (15 when omitted by server)
}

const (
	wsOfferDeflate    = "permessage-deflate; client_max_window_bits"
	maxWSExtElements  = 16
	maxWSExtParams    = 16
	maxWSExtHeaderLen = 8 << 10
)

type wsExtParam struct {
	name   string
	hasVal bool
	val    string
}

type wsExtElem struct {
	name   string
	params []wsExtParam
}

// parseWSExtensions parses and validates the Sec-WebSocket-Extensions
// response header values (RFC 6455 §9.1, RFC 7692 §7.1). It returns the
// canonicalized extension string for WebSocket.extensions and the
// negotiated permessage-deflate parameters.
func parseWSExtensions(values []string, offeredDeflate bool) (string, WebSocketDeflate, error) {
	var exts []wsExtElem
	totalLen := 0
	for _, raw := range values {
		totalLen += len(raw)
		if totalLen > maxWSExtHeaderLen {
			return "", WebSocketDeflate{}, wsErr("Sec-WebSocket-Extensions header too large")
		}
		s := trimWSOWS(raw)
		if s == "" {
			if len(values) > 1 {
				// Multiple header lines with an empty one represent an empty
				// list element (e.g. ", permessage-deflate") and can hide a
				// second header line from single-value lookups.
				return "", WebSocketDeflate{}, wsErr("malformed Sec-WebSocket-Extensions header")
			}
			continue
		}
		parsed, err := parseWSExtLine(s)
		if err != nil {
			return "", WebSocketDeflate{}, err
		}
		if len(exts)+len(parsed) > maxWSExtElements {
			return "", WebSocketDeflate{}, wsErr("too many WebSocket extensions")
		}
		exts = append(exts, parsed...)
	}
	if len(exts) == 0 {
		return "", WebSocketDeflate{}, nil
	}
	if !offeredDeflate {
		return "", WebSocketDeflate{}, wsErr("unexpected extensions")
	}
	if len(exts) > 1 {
		return "", WebSocketDeflate{}, wsErr("unexpected multiple WebSocket extensions")
	}
	ext := exts[0]
	if ext.name != "permessage-deflate" {
		return "", WebSocketDeflate{}, wsErr("unsupported extension %q", ext.name)
	}
	cfg := WebSocketDeflate{
		Enabled:             true,
		ServerMaxWindowBits: 15,
		ClientMaxWindowBits: 15,
	}
	var (
		seenSNCT, seenCNCT, seenSMWB, seenCMWB bool
		canon                                  strings.Builder
	)
	canon.WriteString("permessage-deflate")
	for _, p := range ext.params {
		switch p.name {
		case "server_no_context_takeover":
			if seenSNCT || p.hasVal {
				return "", WebSocketDeflate{}, wsErr("invalid permessage-deflate parameter %q", p.name)
			}
			seenSNCT = true
			cfg.ServerNoContextTakeover = true
			canon.WriteString("; server_no_context_takeover")
		case "client_no_context_takeover":
			if seenCNCT || p.hasVal {
				return "", WebSocketDeflate{}, wsErr("invalid permessage-deflate parameter %q", p.name)
			}
			seenCNCT = true
			cfg.ClientNoContextTakeover = true
			canon.WriteString("; client_no_context_takeover")
		case "server_max_window_bits":
			if seenSMWB || !p.hasVal {
				return "", WebSocketDeflate{}, wsErr("invalid permessage-deflate parameter %q", p.name)
			}
			bits, ok := parseWindowBits(p.val)
			if !ok {
				return "", WebSocketDeflate{}, wsErr("invalid server_max_window_bits %q", p.val)
			}
			seenSMWB = true
			cfg.ServerMaxWindowBits = bits
			canon.WriteString("; server_max_window_bits=" + p.val)
		case "client_max_window_bits":
			if seenCMWB || !p.hasVal {
				return "", WebSocketDeflate{}, wsErr("invalid permessage-deflate parameter %q", p.name)
			}
			bits, ok := parseWindowBits(p.val)
			if !ok {
				return "", WebSocketDeflate{}, wsErr("invalid client_max_window_bits %q", p.val)
			}
			seenCMWB = true
			cfg.ClientMaxWindowBits = bits
			canon.WriteString("; client_max_window_bits=" + p.val)
		default:
			return "", WebSocketDeflate{}, wsErr("unknown permessage-deflate parameter %q", p.name)
		}
	}
	return canon.String(), cfg, nil
}

// parseWindowBits parses an RFC 7692 max_window_bits value: a decimal
// integer in [8, 15] with no leading zeros.
func parseWindowBits(s string) (int, bool) {
	switch s {
	case "8":
		return 8, true
	case "9":
		return 9, true
	case "10":
		return 10, true
	case "11":
		return 11, true
	case "12":
		return 12, true
	case "13":
		return 13, true
	case "14":
		return 14, true
	case "15":
		return 15, true
	}
	return 0, false
}

func trimWSOWS(s string) string {
	return strings.Trim(s, " \t")
}

// parseWSExtLine parses one non-empty Sec-WebSocket-Extensions header
// line according to RFC 6455 §9.1:
//
//	extension-list = 1#extension
//	extension      = token *( ";" token [ "=" ( token / quoted-string ) ] )
func parseWSExtLine(s string) ([]wsExtElem, error) {
	var out []wsExtElem
	i := 0
	skipOWS := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
	}
	readToken := func() string {
		start := i
		for i < len(s) && isTokenByte(s[i]) {
			i++
		}
		return s[start:i]
	}
	for {
		skipOWS()
		name := readToken()
		if name == "" {
			return nil, wsErr("malformed Sec-WebSocket-Extensions header")
		}
		elem := wsExtElem{name: name}
		for {
			skipOWS()
			if i >= len(s) || s[i] != ';' {
				break
			}
			i++ // consume ';'
			skipOWS()
			pname := readToken()
			if pname == "" {
				return nil, wsErr("malformed Sec-WebSocket-Extensions parameter")
			}
			skipOWS()
			var p wsExtParam
			p.name = pname
			if i < len(s) && s[i] == '=' {
				p.hasVal = true
				i++ // consume '='
				skipOWS()
				if i < len(s) && s[i] == '"' {
					val, next, ok := readWSQuotedString(s, i)
					if !ok {
						return nil, wsErr("malformed quoted-string in Sec-WebSocket-Extensions")
					}
					p.val = val
					i = next
				} else {
					val := readToken()
					if val == "" {
						return nil, wsErr("missing value in Sec-WebSocket-Extensions parameter %q", pname)
					}
					p.val = val
				}
			}
			if len(elem.params) >= maxWSExtParams {
				return nil, wsErr("too many Sec-WebSocket-Extensions parameters")
			}
			elem.params = append(elem.params, p)
		}
		if len(out) >= maxWSExtElements {
			return nil, wsErr("too many WebSocket extensions")
		}
		out = append(out, elem)
		skipOWS()
		if i == len(s) {
			return out, nil
		}
		if s[i] != ',' {
			return nil, wsErr("unexpected character in Sec-WebSocket-Extensions")
		}
		i++ // consume ',' and require another extension
	}
}

// readWSQuotedString reads an HTTP quoted-string starting at s[start] == '"'.
func readWSQuotedString(s string, start int) (string, int, bool) {
	if start >= len(s) || s[start] != '"' {
		return "", start, false
	}
	var b strings.Builder
	for i := start + 1; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			return b.String(), i + 1, true
		}
		if c == '\\' {
			i++
			if i >= len(s) {
				return "", start, false
			}
			ec := s[i]
			if ec != '\t' && (ec < 0x20 || ec > 0x7e) {
				return "", start, false
			}
			b.WriteByte(ec)
			continue
		}
		if c != '\t' && (c < 0x20 || c > 0x7e) {
			return "", start, false
		}
		b.WriteByte(c)
	}
	return "", start, false
}
