package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// HTTP plumbing shared by the adapters: one client per endpoint without
// cookies or redirects (an API key is never forwarded to another host),
// bounded error bodies, Retry-After handling and retries of rate-limited
// or overloaded calls before any output was streamed.

// UserAgent is sent with every request.
const UserAgent = "browser-go-assistant/1.0"

// Retry policy.
var (
	maxRetries    = 3
	maxRetryWait  = 60 * time.Second // longer Retry-After: fail with a message instead
	baseRetryWait = 1500 * time.Millisecond
	callTimeout   = 15 * time.Minute // one model call, end to end
)

// AuthStyle is how an endpoint takes the API key.
type AuthStyle string

const (
	AuthBearer AuthStyle = "bearer"         // Authorization: Bearer KEY
	AuthXAPI   AuthStyle = "x-api-key"      // x-api-key: KEY (Anthropic)
	AuthGoog   AuthStyle = "x-goog-api-key" // x-goog-api-key: KEY (Gemini)
	AuthNone   AuthStyle = "none"
)

// Endpoint is the transport of one configured provider.
type Endpoint struct {
	BaseURL string            // e.g. https://api.openai.com/v1 (no trailing slash)
	Key     string            // API key ("" for local servers)
	Auth    AuthStyle         // "" = the API's native style
	Headers map[string]string // extra headers (OpenRouter attribution, ...)
	Client  *http.Client      // nil: NewHTTPClient()
	Limits  Limits            // zero: DefaultLimits
}

func (e *Endpoint) limits() Limits {
	if e.Limits.MaxEvent == 0 {
		return DefaultLimits
	}
	return e.Limits
}

// setAuth adds the key in style st (e.Auth if set).
func (e *Endpoint) setAuth(h http.Header, st AuthStyle) {
	if e.Auth != "" {
		st = e.Auth
	}
	if e.Key == "" {
		return
	}
	switch st {
	case AuthBearer:
		h.Set("Authorization", "Bearer "+e.Key)
	case AuthXAPI:
		h.Set("x-api-key", e.Key)
	case AuthGoog:
		h.Set("x-goog-api-key", e.Key)
	}
}

func (e *Endpoint) client() *http.Client {
	if e.Client == nil {
		e.Client = NewHTTPClient()
	}
	return e.Client
}

// NewHTTPClient returns the client the assistant uses: no cookie jar, no
// redirects, bounded connection and header timeouts. The stream itself is
// bounded by Limits.Idle and the call timeout.
func NewHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                  http.ProxyFromEnvironment,
		DialContext:            (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:    20 * time.Second,
		ResponseHeaderTimeout:  5 * time.Minute, // local servers load the model first
		ExpectContinueTimeout:  time.Second,
		MaxIdleConns:           8,
		IdleConnTimeout:        90 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		ForceAttemptHTTP2:      true,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// post sends a JSON request and returns the response once it has a 2xx
// status, retrying 408/429/5xx/529 with backoff. auth sets the
// authentication headers on each attempt.
func (e *Endpoint) post(ctx context.Context, url string, body any, auth func(h http.Header), emit func(Event)) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return e.do(ctx, http.MethodPost, url, b, auth, emit)
}

func (e *Endpoint) do(ctx context.Context, method, url string, body []byte, auth func(h http.Header), emit func(Event)) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, url, rd)
		if err != nil {
			return nil, e.scrub(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range e.Headers {
			req.Header.Set(k, v)
		}
		if auth != nil {
			auth(req.Header)
		}
		resp, err := e.client().Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, e.scrub(err)
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		apiErr := e.readError(resp)
		resp.Body.Close()
		if !apiErr.Retryable || attempt >= maxRetries {
			return nil, apiErr
		}
		wait := apiErr.RetryAfter
		if wait > maxRetryWait {
			apiErr.Message = strings.TrimSpace(apiErr.Message + " (the provider asks to wait " + wait.Round(time.Second).String() + ")")
			return nil, apiErr
		}
		if wait <= 0 {
			wait = baseRetryWait << attempt
			if wait/2 > 0 {
				wait += time.Duration(rand.Int64N(int64(wait / 2)))
			}
		}
		if emit != nil {
			emit(Event{Kind: EvRetry, Wait: wait, Text: apiErr.Error()})
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// get fetches a JSON document (model lists) into v, bounded by MaxBody.
func (e *Endpoint) get(ctx context.Context, url string, auth func(h http.Header), v any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := e.do(ctx, http.MethodGet, url, nil, auth, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	lim := e.limits().MaxBody
	data, err := io.ReadAll(io.LimitReader(resp.Body, lim+1))
	if err != nil {
		return e.scrub(err)
	}
	if int64(len(data)) > lim {
		return ErrTooLarge
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	return nil
}

// readError turns a non-2xx response into an APIError.
func (e *Endpoint) readError(resp *http.Response) *APIError {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, int64(e.limits().MaxError)))
	ae := &APIError{Status: resp.StatusCode}
	ae.Type, ae.Message = parseErrorBody(data)
	if ae.Message == "" {
		ae.Message = http.StatusText(resp.StatusCode)
	}
	ae.Message = e.clean(ae.Message)
	ae.Type = e.clean(oneLineCut(ae.Type, 60))
	ae.RetryAfter = retryAfter(resp.Header, time.Now())
	switch resp.StatusCode {
	case 408, 409, 429, 500, 502, 503, 504, 529:
		ae.Retryable = true
	}
	if strings.EqualFold(resp.Header.Get("x-should-retry"), "false") {
		ae.Retryable = false
	}
	// quota/billing exhaustion is a 429 that retrying does not fix
	switch ae.Type {
	case "insufficient_quota", "billing_hard_limit_reached", "credit_balance_exhausted":
		ae.Retryable = false
	}
	return ae
}

// parseErrorBody extracts (type, message) from the error shapes of the
// supported APIs: {"error":{"message","type"|"code"|"status"}} (OpenAI,
// Anthropic, Gemini, OpenRouter), [{"error":{...}}] (Gemini), {"message"}
// or {"detail"} (local servers), or plain text.
func parseErrorBody(data []byte) (typ, msg string) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return "", ""
	}
	type errObj struct {
		Message string          `json:"message"`
		Type    string          `json:"type"`
		Code    json.RawMessage `json:"code"`
		Status  string          `json:"status"`
	}
	var one struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Detail  json.RawMessage `json:"detail"`
	}
	if data[0] == '[' {
		var arr []json.RawMessage
		if json.Unmarshal(data, &arr) == nil && len(arr) > 0 {
			data = arr[0]
		}
	}
	if json.Unmarshal(data, &one) == nil {
		if len(one.Error) > 0 {
			var eo errObj
			if json.Unmarshal(one.Error, &eo) == nil && (eo.Message != "" || eo.Type != "" || eo.Status != "") {
				typ = eo.Type
				if typ == "" && len(eo.Code) > 0 && eo.Code[0] == '"' {
					_ = json.Unmarshal(eo.Code, &typ)
				}
				if typ == "" {
					typ = eo.Status
				}
				return typ, eo.Message
			}
			var s string
			if json.Unmarshal(one.Error, &s) == nil {
				return "", s
			}
		}
		if one.Message != "" {
			return "", one.Message
		}
		if len(one.Detail) > 0 {
			var s string
			if json.Unmarshal(one.Detail, &s) == nil {
				return "", s
			}
			return "", string(one.Detail)
		}
	}
	if utf8.Valid(data) && !bytes.HasPrefix(data, []byte("<")) {
		return "", string(data)
	}
	return "", ""
}

// retryAfter reads retry-after-ms, Retry-After (seconds or HTTP date)
// and Anthropic's/OpenAI's reset headers are ignored (not for retries).
func retryAfter(h http.Header, now time.Time) time.Duration {
	if v := strings.TrimSpace(h.Get("retry-after-ms")); v != "" {
		if ms, err := strconv.ParseFloat(v, 64); err == nil && ms >= 0 && ms < 1e9 {
			return time.Duration(ms * float64(time.Millisecond))
		}
	}
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil {
		if s < 0 || s > 1e6 {
			return 0
		}
		return time.Duration(s * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 && d < 1e6*time.Second {
			return d
		}
	}
	return 0
}

// clean makes provider text safe to show: the key redacted, control and
// bidi characters removed, one line, at most 600 runes.
func (e *Endpoint) clean(s string) string {
	if e.Key != "" && len(e.Key) >= 4 {
		s = strings.ReplaceAll(s, e.Key, "[redacted]")
	}
	return oneLineCut(s, 600)
}

// scrub removes the key from a transport error (URLs with ?key= are
// never built, but be safe).
func (e *Endpoint) scrub(err error) error {
	if err == nil || e.Key == "" || len(e.Key) < 4 || !strings.Contains(err.Error(), e.Key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), e.Key, "[redacted]"))
}

// oneLineCut collapses whitespace, drops control/bidi characters and cuts
// at n runes.
func oneLineCut(s string, n int) string {
	if len(s) > 8*n {
		s = s[:8*n]
	}
	var b strings.Builder
	space := false
	count := 0
	for _, r := range s {
		if r == utf8.RuneError || isBidiOrControl(r) && !unicode.IsSpace(r) {
			continue
		}
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
			count++
		}
		if count >= n {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func isBidiOrControl(r rune) bool {
	if r < 0x20 || (r >= 0x7f && r < 0xa0) {
		return true
	}
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c,
		r >= 0x200b && r <= 0x200d, r == 0xfeff:
		return true
	}
	return false
}

// stream runs fn over the events of resp's body with e's limits, inside
// the per-call timeout. fn returns done=true at the terminal event.
func (e *Endpoint) stream(resp *http.Response, fn func(ev sseEvent) (done bool, err error)) error {
	defer resp.Body.Close()
	r := newSSEReader(resp.Body, e.limits())
	defer r.close()
	for {
		ev, err := r.next()
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		if err != nil {
			return e.scrub(err)
		}
		done, err := fn(ev)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

// withCallTimeout bounds one model call.
func withCallTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, callTimeout)
}

// joinURL joins a base URL and a path with exactly one slash.
func joinURL(base, path string) string {
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}
