package ipp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Default CUPS endpoints.
// (Linux; macOS: /private/var/run/cupsd, /var being a link to /private/var).
var cupsSockets = []string{"/run/cups/cups.sock", "/var/run/cups/cups.sock", "/private/var/run/cupsd"}

const (
	cupsPort       = "631"
	queryTimeout   = 30 * time.Second
	minJobTimeout  = 2 * time.Minute
	maxJobTimeout  = 30 * time.Minute
	maxDocumentLen = 1 << 30 // refuse to send documents above 1 GiB
)

// ErrAuthRequired is returned when the server wants credentials (HTTP 401
// or IPP client-error-not-authenticated/not-authorized). Basic and
// Negotiate authentication are not implemented.
var ErrAuthRequired = errors.New("ipp: the print server requires authentication")

// ErrNoServer is returned when no print server answers.
var ErrNoServer = errors.New("ipp: no print server (CUPS) is running")

// StatusError is a non-successful IPP status.
type StatusError struct {
	Code    uint16
	Message string // status-message, if any
}

func (e *StatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("ipp: status %#04x: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("ipp: status %#04x", e.Code)
}

func (e *StatusError) Unwrap() error {
	if e.Code == StatusClientNotAuthenticated || e.Code == StatusClientNotAuthorized {
		return ErrAuthRequired
	}
	return nil
}

// Config selects the server. The zero value means the local CUPS server.
type Config struct {
	// Server is "host[:port]" or the path of a unix socket (starting with
	// '/'). Empty: $CUPS_SERVER, else the CUPS socket if it exists, else
	// localhost:631.
	Server string
	// HTTPClient overrides the transport (tests). Its Transport must
	// reach Server.
	HTTPClient *http.Client
	// User is requesting-user-name (default: the current user).
	User string
}

// Client talks IPP to one server. It is safe for concurrent use.
type Client struct {
	base   string // http://host:port, no trailing slash
	host   string // host[:port] used in ipp:// URIs
	hc     *http.Client
	user   string
	nextID atomic.Uint32
}

// NewClient returns a client for the local CUPS server.
func NewClient() *Client { return NewClientConfig(Config{}) }

// NewClientConfig returns a client for cfg.
func NewClientConfig(cfg Config) *Client {
	c := &Client{user: cfg.User}
	if c.user == "" {
		c.user = currentUser()
	}
	server := cfg.Server
	if server == "" {
		server = serverFromEnv()
	}
	var socket string
	switch {
	case strings.HasPrefix(server, "/"):
		socket = server
	case server == "":
		for _, s := range cupsSockets {
			if fi, err := os.Stat(s); err == nil && fi.Mode()&os.ModeSocket != 0 {
				socket = s
				break
			}
		}
	}
	if socket != "" {
		// over the socket CUPS expects Host: localhost
		c.base, c.host = "http://localhost", "localhost"
	} else {
		if server == "" {
			server = "localhost"
		}
		host := server
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(strings.Trim(host, "[]"), cupsPort)
		}
		c.base, c.host = "http://"+host, host
	}
	if cfg.HTTPClient != nil {
		c.hc = cfg.HTTPClient
		return c
	}
	tr := &http.Transport{
		Proxy:                 nil, // never send print jobs through a proxy
		MaxIdleConns:          2,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		DisableCompression:    true,
	}
	if socket != "" {
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, "unix", socket)
			if err != nil && cfg.Server == "" {
				// stale socket file: fall back to the TCP port
				if conn2, err2 := dialer.DialContext(ctx, "tcp", "localhost:"+cupsPort); err2 == nil {
					return conn2, nil
				}
			}
			return conn, err
		}
	} else {
		tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	c.hc = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return c
}

// serverFromEnv reads $CUPS_SERVER ("host[:port]", "host:port/version=1.1"
// or a socket path).
func serverFromEnv() string {
	s := strings.TrimSpace(os.Getenv("CUPS_SERVER"))
	if s == "" || strings.HasPrefix(s, "/") {
		return s
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if strings.ContainsAny(s, " \t\r\n@?#") {
		return ""
	}
	return s
}

func currentUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	for _, k := range []string{"USER", "LOGNAME", "USERNAME"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return "anonymous"
}

// PrinterURI returns the ipp:// URI of the named CUPS queue.
func (c *Client) PrinterURI(name string) string {
	return "ipp://" + c.host + "/printers/" + url.PathEscape(name)
}

func validPrinterName(name string) error {
	if name == "" || len(name) > 127 || name == "." || name == ".." {
		return errors.New("ipp: bad printer name")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7F || r == '/' || r == '#' || r == '\\' {
			return errors.New("ipp: bad printer name")
		}
	}
	return nil
}

// newRequest starts a request with the mandatory operation attributes.
func (c *Client) newRequest(op uint16) *Message {
	return &Message{
		Version:   [2]byte{1, 1},
		Code:      op,
		RequestID: c.nextID.Add(1),
		Groups: []Group{{Tag: TagOperationGroup, Attrs: []Attribute{
			Attr("attributes-charset", Charset("utf-8")),
			Attr("attributes-natural-language", Language("en")),
		}}},
	}
}

// Do sends req to resource ("/", "/printers/NAME", ...), followed by doc
// (may be nil), and returns the decoded response. Non-successful IPP
// statuses are returned as *StatusError along with the response.
func (c *Client) Do(ctx context.Context, resource string, req *Message, doc io.Reader) (*Message, error) {
	head, err := req.Encode()
	if err != nil {
		return nil, err
	}
	var body io.Reader = bytes.NewReader(head)
	if doc != nil {
		body = io.MultiReader(body, doc)
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+resource, body)
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/ipp")
	hreq.Header.Set("Accept", "application/ipp")
	resp, err := c.hc.Do(hreq)
	if err != nil {
		var oe *net.OpError
		if errors.As(err, &oe) && oe.Op == "dial" {
			return nil, fmt.Errorf("%w: %v", ErrNoServer, err)
		}
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, ErrAuthRequired
	case resp.StatusCode == http.StatusUpgradeRequired:
		return nil, errors.New("ipp: the print server requires TLS (not supported)")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("ipp: HTTP status %s", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(strings.ToLower(ct), "application/ipp") {
		return nil, fmt.Errorf("ipp: unexpected response type %q", ct)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxMessageSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxMessageSize {
		return nil, errors.New("ipp: response too large")
	}
	m, err := Decode(data)
	if err != nil {
		return nil, err
	}
	if m.RequestID != req.RequestID {
		return nil, malformed("request id %d answered with %d", req.RequestID, m.RequestID)
	}
	if m.Code > 0x00FF {
		return m, &StatusError{Code: m.Code, Message: m.Group(TagOperationGroup).String("status-message")}
	}
	return m, nil
}

func withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

// printerAttrs is what Printers and Printer ask for.
var printerAttrs = []string{
	"printer-name", "printer-uri-supported", "printer-info", "printer-location",
	"printer-make-and-model", "printer-state", "printer-state-message", "printer-state-reasons",
	"printer-is-accepting-jobs", "document-format-supported", "media-supported", "media-default",
	"sides-supported", "sides-default", "print-color-mode-supported", "print-color-mode-default",
	"color-supported", "copies-supported", "printer-type", "printer-uuid",
	"multiple-document-handling-supported", "number-up-supported", "print-quality-supported",
	"media-source-supported", "pwg-raster-document-resolution-supported",
	"pwg-raster-document-type-supported", "pwg-raster-document-sheet-back",
}

func requested(names []string) Attribute {
	vals := make([]Value, len(names))
	for i, n := range names {
		vals[i] = Keyword(n)
	}
	return Attr("requested-attributes", vals...)
}

// Printer is a print queue.
type Printer struct {
	Name         string
	URI          string // printer-uri-supported (first)
	Info         string // human-readable description
	Location     string
	Model        string // printer-make-and-model
	State        string // "idle", "processing", "stopped"
	StateMessage string
	Accepting    bool
	Default      bool
	Formats      []string // document-format-supported
	Media        []string // PWG media names (media-supported)
	DefaultMedia string
	Sides        []string
	Color        bool // supports color output
	Duplex       bool // supports two-sided output
	MaxCopies    int  // upper bound of copies-supported (0: unknown)

	// Optional capabilities (caps.go).
	UUID      string   // printer-uuid without "urn:uuid:", lowercase
	Collate   bool     // uncollated copies can be requested
	NumberUp  []int    // number-up values besides 1, ascending
	Qualities []string // "draft", "normal", "high" (print-quality-supported)
	Sources   []string // media-source-supported keywords
	// PWG Raster (image/pwg-raster) parameters for printers without PDF.
	RasterResolutions []int    // dpi (square resolutions only), ascending
	RasterTypes       []string // pwg-raster-document-type-supported ("srgb_8", "sgray_8", ...)
	SheetBack         string   // pwg-raster-document-sheet-back ("normal", "flipped", "rotated", "manual-tumble")
}

// DisplayName is Info, or Name when there is no description.
func (p Printer) DisplayName() string {
	if p.Info != "" {
		return p.Info
	}
	return p.Name
}

// SupportsPDF reports whether the queue accepts application/pdf (true
// when it does not say).
func (p Printer) SupportsPDF() bool {
	if len(p.Formats) == 0 {
		return true
	}
	for _, f := range p.Formats {
		if strings.EqualFold(f, "application/pdf") {
			return true
		}
	}
	return false
}

var printerStates = map[int32]string{3: "idle", 4: "processing", 5: "stopped"}

func printerFrom(g *Group) Printer {
	p := Printer{
		Name:         g.String("printer-name"),
		URI:          g.String("printer-uri-supported"),
		Info:         g.String("printer-info"),
		Location:     g.String("printer-location"),
		Model:        g.String("printer-make-and-model"),
		StateMessage: g.String("printer-state-message"),
		Formats:      g.Strings("document-format-supported"),
		Media:        g.Strings("media-supported"),
		DefaultMedia: g.String("media-default"),
		Sides:        g.Strings("sides-supported"),
		Accepting:    true,
	}
	if s, ok := g.Int("printer-state"); ok {
		p.State = printerStates[s]
	}
	if a, ok := g.Int("printer-is-accepting-jobs"); ok {
		p.Accepting = a != 0
	}
	for _, m := range g.Strings("print-color-mode-supported") {
		if m == "color" || m == "auto" {
			p.Color = true
		}
	}
	if c, ok := g.Int("color-supported"); ok && c != 0 {
		p.Color = true
	}
	for _, s := range p.Sides {
		if strings.HasPrefix(s, "two-sided") {
			p.Duplex = true
		}
	}
	if a := g.Get("copies-supported"); a != nil && len(a.Values) > 0 && a.Values[0].Tag == TagRange {
		if v := a.Values[0].Range[1]; v > 0 { // hostile printers: keep the "0: unknown" contract
			p.MaxCopies = int(min(v, 9999))
		}
	}
	parseCaps(g, &p)
	return p
}

// Printers lists the server's print queues (CUPS-Get-Printers), the
// default one (CUPS-Get-Default) marked.
func (c *Client) Printers(ctx context.Context) ([]Printer, error) {
	ctx, cancel := withTimeout(ctx, queryTimeout)
	defer cancel()
	req := c.newRequest(OpCUPSGetPrinters)
	op := &req.Groups[0]
	op.Attrs = append(op.Attrs, requested(printerAttrs), Attr("requesting-user-name", Name(c.user)))
	resp, err := c.Do(ctx, "/", req, nil)
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) && se.Code == StatusClientNotFound {
			return nil, nil // no printers configured
		}
		return nil, err
	}
	var out []Printer
	for _, g := range resp.GroupsOf(TagPrinterGroup) {
		p := printerFrom(g)
		if p.Name == "" {
			continue
		}
		out = append(out, p)
	}
	if def, err := c.DefaultPrinter(ctx); err == nil && def != "" {
		for i := range out {
			if out[i].Name == def {
				out[i].Default = true
			}
		}
	}
	return out, nil
}

// DefaultPrinter returns the name of the server's default queue ("" if
// none).
func (c *Client) DefaultPrinter(ctx context.Context) (string, error) {
	ctx, cancel := withTimeout(ctx, queryTimeout)
	defer cancel()
	req := c.newRequest(OpCUPSGetDefault)
	req.Groups[0].Attrs = append(req.Groups[0].Attrs, requested([]string{"printer-name"}))
	resp, err := c.Do(ctx, "/", req, nil)
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) && se.Code == StatusClientNotFound {
			return "", nil
		}
		return "", err
	}
	return resp.Group(TagPrinterGroup).String("printer-name"), nil
}

// Printer returns the attributes of one queue (Get-Printer-Attributes).
func (c *Client) Printer(ctx context.Context, name string) (Printer, error) {
	if err := validPrinterName(name); err != nil {
		return Printer{}, err
	}
	p, err := c.printerAttributes(ctx, c.PrinterURI(name), "/printers/"+url.PathEscape(name))
	if err == nil && p.Name == "" {
		p.Name = name
	}
	return p, err
}

// printerAttributes sends Get-Printer-Attributes for uri to resource.
func (c *Client) printerAttributes(ctx context.Context, uri, resource string) (Printer, error) {
	ctx, cancel := withTimeout(ctx, queryTimeout)
	defer cancel()
	req := c.newRequest(OpGetPrinterAttributes)
	op := &req.Groups[0]
	op.Attrs = append(op.Attrs, Attr("printer-uri", URI(uri)),
		Attr("requesting-user-name", Name(c.user)), requested(printerAttrs))
	resp, err := c.Do(ctx, resource, req, nil)
	if err != nil {
		return Printer{}, err
	}
	return printerFrom(resp.Group(TagPrinterGroup)), nil
}

// JobOptions are the job template attributes of PrintPDF. Zero values
// leave the printer's defaults.
type JobOptions struct {
	Name       string   // job-name (e.g. the page title)
	Copies     int      // >= 1
	Media      string   // PWG media name, e.g. MediaA4 or MediaName(w, h)
	Sides      string   // SidesOneSided, SidesLongEdge, SidesShortEdge
	ColorMode  string   // "color" or "monochrome"
	Landscape  bool     // orientation-requested (normally implied by the PDF)
	PageRanges [][2]int // 1-based inclusive ranges; nil = all
	// Format overrides document-format (default application/pdf, falling
	// back to application/octet-stream when the queue does not list PDF).
	Format string
	// Optional capabilities (Printer.Collate, NumberUp, Qualities,
	// Sources); zero values leave the printer's defaults.
	Uncollated bool   // separate-documents-uncollated-copies (with Copies > 1)
	NumberUp   int    // number-up (> 1)
	Quality    string // "draft", "normal" or "high" (print-quality)
	Source     string // media-source keyword (sent in media-col with the size of Media)
}

// Sides keywords.
const (
	SidesOneSided  = "one-sided"
	SidesLongEdge  = "two-sided-long-edge"
	SidesShortEdge = "two-sided-short-edge"
)

func (o JobOptions) jobAttrs() []Attribute {
	var attrs []Attribute
	if o.Copies > 1 {
		n := o.Copies
		if n > 9999 {
			n = 9999
		}
		attrs = append(attrs, Attr("copies", Integer(int32(n))))
	}
	if o.Uncollated && o.Copies > 1 {
		attrs = append(attrs, Attr("multiple-document-handling", Keyword("separate-documents-uncollated-copies")))
	}
	if o.Source != "" && validKeyword(o.Source) {
		// media and media-col are mutually exclusive: the size goes into
		// media-col with the source
		var members []Attribute
		if w, h, ok := MediaSize(o.Media); ok {
			members = append(members, Attr("media-size", Value{Tag: TagBeginCollection, Members: []Attribute{
				Attr("x-dimension", Integer(int32(math.Round(w*100)))),
				Attr("y-dimension", Integer(int32(math.Round(h*100)))),
			}}))
		}
		members = append(members, Attr("media-source", Keyword(o.Source)))
		attrs = append(attrs, Attr("media-col", Value{Tag: TagBeginCollection, Members: members}))
	} else if o.Media != "" {
		attrs = append(attrs, Attr("media", Keyword(o.Media)))
	}
	if o.NumberUp > 1 && o.NumberUp <= 100 {
		attrs = append(attrs, Attr("number-up", Integer(int32(o.NumberUp))))
	}
	if q, ok := qualityEnums[o.Quality]; ok {
		attrs = append(attrs, Attr("print-quality", Enum(q)))
	}
	if o.Sides != "" {
		attrs = append(attrs, Attr("sides", Keyword(o.Sides)))
	}
	if o.ColorMode != "" {
		attrs = append(attrs, Attr("print-color-mode", Keyword(o.ColorMode)))
	}
	if o.Landscape {
		attrs = append(attrs, Attr("orientation-requested", Enum(4)))
	}
	var ranges []Value
	for _, r := range o.PageRanges {
		if len(ranges) >= 100 {
			break
		}
		a, b := r[0], r[1]
		if a < 1 || b < a {
			continue
		}
		if b > 1<<30 {
			b = 1 << 30
		}
		ranges = append(ranges, RangeOf(int32(a), int32(b)))
	}
	if len(ranges) > 0 {
		attrs = append(attrs, Attr("page-ranges", ranges...))
	}
	return attrs
}

// PrintPDF submits a PDF document to the named queue (Print-Job) and
// returns the job id.
func (c *Client) PrintPDF(ctx context.Context, printer string, pdf []byte, o JobOptions) (int, error) {
	if err := validPrinterName(printer); err != nil {
		return 0, err
	}
	if len(pdf) == 0 || len(pdf) > maxDocumentLen {
		return 0, errors.New("ipp: bad document size")
	}
	timeout := minJobTimeout + time.Duration(len(pdf)/(1<<20))*time.Second // ~1 MB/s worst case
	if timeout > maxJobTimeout {
		timeout = maxJobTimeout
	}
	ctx, cancel := withTimeout(ctx, timeout)
	defer cancel()
	format := o.Format
	if format == "" {
		format = "application/pdf"
		if p, err := c.Printer(ctx, printer); err == nil && !p.SupportsPDF() {
			format = "application/octet-stream"
		}
	}
	uri, res := c.PrinterURI(printer), "/printers/"+url.PathEscape(printer)
	id, err := c.printJob(ctx, uri, res, bytes.NewReader(pdf), o, format)
	var se *StatusError
	if errors.As(err, &se) && se.Code == StatusClientFormatNotSupported && format == "application/pdf" && o.Format == "" {
		id, err = c.printJob(ctx, uri, res, bytes.NewReader(pdf), o, "application/octet-stream")
	}
	return id, err
}

// printJob sends Print-Job for printer uri to resource with the document
// read from doc (at most maxDocumentLen bytes).
func (c *Client) printJob(ctx context.Context, uri, resource string, doc io.Reader, o JobOptions, format string) (int, error) {
	req := c.newRequest(OpPrintJob)
	// job names end up in CUPS logs and its web interface: no control
	// characters (C0, DEL, C1), invalid UTF-8 replaced
	name := strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(o.Name, "\uFFFD"))
	if strings.TrimSpace(name) == "" {
		name = "Untitled"
	}
	if len(name) > 255 {
		name = truncUTF8(name, 255)
	}
	op := &req.Groups[0]
	op.Attrs = append(op.Attrs,
		Attr("printer-uri", URI(uri)),
		Attr("requesting-user-name", Name(c.user)),
		Attr("job-name", Name(name)),
		Attr("document-format", MimeType(format)),
	)
	if ja := o.jobAttrs(); len(ja) > 0 {
		req.Groups = append(req.Groups, Group{Tag: TagJobGroup, Attrs: ja})
	}
	resp, err := c.Do(ctx, resource, req, &limitedDoc{r: doc, n: maxDocumentLen})
	if err != nil {
		return 0, err
	}
	id, ok := resp.Group(TagJobGroup).Int("job-id")
	if !ok || id <= 0 {
		return 0, malformed("Print-Job response without job-id")
	}
	return int(id), nil
}

// errDocumentTooLarge ends a streamed document above maxDocumentLen.
var errDocumentTooLarge = errors.New("ipp: document too large")

// limitedDoc fails reads past n bytes (a streamed document must not grow
// without bound).
type limitedDoc struct {
	r io.Reader
	n int64
}

func (l *limitedDoc) Read(p []byte) (int, error) {
	if l.n <= 0 {
		var one [1]byte
		if k, _ := l.r.Read(one[:]); k > 0 {
			return 0, errDocumentTooLarge
		}
		return 0, io.EOF
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	k, err := l.r.Read(p)
	l.n -= int64(k)
	return k, err
}

func truncUTF8(s string, n int) string {
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// JobStatus is the state of a submitted job.
type JobStatus struct {
	State   string // pending, pending-held, processing, processing-stopped, canceled, aborted, completed
	Reasons []string
	Message string
	Done    bool // canceled, aborted or completed
}

var jobStates = map[int32]string{3: "pending", 4: "pending-held", 5: "processing", 6: "processing-stopped",
	7: "canceled", 8: "aborted", 9: "completed"}

// JobState queries a job (Get-Job-Attributes).
func (c *Client) JobState(ctx context.Context, printer string, id int) (JobStatus, error) {
	if err := validPrinterName(printer); err != nil {
		return JobStatus{}, err
	}
	if id <= 0 || id > 1<<31-1 {
		return JobStatus{}, errors.New("ipp: bad job id")
	}
	ctx, cancel := withTimeout(ctx, queryTimeout)
	defer cancel()
	req := c.newRequest(OpGetJobAttributes)
	op := &req.Groups[0]
	op.Attrs = append(op.Attrs,
		Attr("printer-uri", URI(c.PrinterURI(printer))),
		Attr("job-id", Integer(int32(id))),
		Attr("requesting-user-name", Name(c.user)),
		requested([]string{"job-state", "job-state-reasons", "job-state-message"}))
	resp, err := c.Do(ctx, "/jobs/"+strconv.Itoa(id), req, nil)
	if err != nil {
		return JobStatus{}, err
	}
	g := resp.Group(TagJobGroup)
	var st JobStatus
	if s, ok := g.Int("job-state"); ok {
		st.State = jobStates[s]
		st.Done = s >= 7
	}
	st.Reasons = g.Strings("job-state-reasons")
	st.Message = g.String("job-state-message")
	return st, nil
}
