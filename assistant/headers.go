package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Extra headers of custom providers: some OpenAI-compatible gateways
// want their own headers (OpenCode wants x-opencode-session, a company
// proxy a token). Names and non-secret values are stored in the
// settings; values marked secret are stored like an API key (KeyStore,
// HeaderKeyID) and filled in at run time (ProviderConfig.HeaderValues).
// The value {session} is replaced by the chat's random session id.

const (
	MaxExtraHeaders = 16
	maxHeaderValue  = 2048
)

// HeaderKeyID is the KeyStore id of a provider's secret header values
// (a JSON object).
func HeaderKeyID(providerID string) string { return "headers:" + providerID }

// reservedHeaders are set by the HTTP client or the adapters.
var reservedHeaders = map[string]bool{
	"host": true, "content-length": true, "content-type": true, "transfer-encoding": true, "connection": true,
	"upgrade": true, "te": true, "trailer": true, "keep-alive": true, "expect": true, "accept-encoding": true,
	"proxy-authorization": true, "proxy-connection": true, "cookie": true, "user-agent": true, "accept": true,
}

// CheckHeader validates one extra header.
func CheckHeader(name, value string) error {
	if name == "" || len(name) > 100 {
		return errors.New("a header needs a name")
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)) {
			return fmt.Errorf("the header name %q has characters headers cannot have", oneLineCut(name, 40))
		}
	}
	if reservedHeaders[strings.ToLower(name)] || strings.HasPrefix(strings.ToLower(name), "sec-") {
		return fmt.Errorf("the header %s is set by the browser", name)
	}
	if len(value) > maxHeaderValue {
		return fmt.Errorf("the value of %s is too long", name)
	}
	for _, c := range value {
		if c < 0x20 && c != '\t' || c == 0x7f {
			return fmt.Errorf("the value of %s has control characters", name)
		}
	}
	return nil
}

// ParseExtraHeaders parses "Name: value" lines (blank lines ignored).
func ParseExtraHeaders(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, val, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("write each header as Name: value (%q)", oneLineCut(line, 40))
		}
		name, val = strings.TrimSpace(name), strings.TrimSpace(val)
		if err := CheckHeader(name, val); err != nil {
			return nil, err
		}
		if len(out) >= MaxExtraHeaders {
			return nil, fmt.Errorf("at most %d extra headers", MaxExtraHeaders)
		}
		out[name] = val
	}
	return out, nil
}

// HeaderNames lists the names of a provider's extra headers (sorted).
func (c ProviderConfig) HeaderNames() []string {
	var out []string
	for k := range c.Headers {
		out = append(out, k)
	}
	out = append(out, c.SecretHeaders...)
	sort.Strings(out)
	return out
}

// ParseHeaderValues decodes the stored secret header values.
func ParseHeaderValues(raw string) map[string]string {
	var m map[string]string
	if raw == "" || len(raw) > 64<<10 || json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	return m
}

// extraHeaders returns cfg's headers to send ({session} replaced).
func (c ProviderConfig) extraHeaders(session string) map[string]string {
	if len(c.Headers) == 0 && len(c.SecretHeaders) == 0 {
		return nil
	}
	out := map[string]string{}
	set := func(k, v string) {
		if CheckHeader(k, v) == nil && len(out) < MaxExtraHeaders {
			out[k] = strings.ReplaceAll(v, "{session}", session)
		}
	}
	for k, v := range c.Headers {
		set(k, v)
	}
	for _, k := range c.SecretHeaders {
		if v, ok := c.HeaderValues[k]; ok {
			set(k, v)
		}
	}
	return out
}

// secretHeaderValues returns the values of cfg's secret headers as
// sent ({session} replaced): the endpoint redacts them from errors.
func (c ProviderConfig) secretHeaderValues(session string) []string {
	var out []string
	for _, k := range c.SecretHeaders {
		if v, ok := c.HeaderValues[k]; ok && v != "" && len(out) < MaxExtraHeaders {
			out = append(out, strings.ReplaceAll(v, "{session}", session))
		}
	}
	return out
}

// normalizeHeaders drops invalid stored headers.
func (c *ProviderConfig) normalizeHeaders(custom bool) {
	if !custom {
		c.Headers, c.SecretHeaders = nil, nil
		return
	}
	var keep map[string]string
	for k, v := range c.Headers {
		if CheckHeader(k, v) == nil && len(keep) < MaxExtraHeaders {
			if keep == nil {
				keep = map[string]string{}
			}
			keep[k] = v
		}
	}
	c.Headers = keep
	var sec []string
	seen := map[string]bool{}
	for _, k := range c.SecretHeaders {
		if CheckHeader(k, "") == nil && !seen[k] && len(sec) < MaxExtraHeaders {
			seen[k] = true
			sec = append(sec, k)
		}
	}
	c.SecretHeaders = sec
}
