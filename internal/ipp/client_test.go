package ipp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeCUPS is a minimal IPP server for the client's operations.
type fakeCUPS struct {
	t        *testing.T
	mu       sync.Mutex
	reqs     []*Message
	paths    []string
	formatNo bool // answer client-error-document-format-not-supported to PDF jobs
	noPDF    bool // the queue does not list application/pdf
	status   int  // HTTP status override
	ippCode  uint16
}

func (f *fakeCUPS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/ipp" {
		http.Error(w, "bad request", 400)
		return
	}
	req, err := Decode(body)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.paths = append(f.paths, r.URL.Path)
	f.mu.Unlock()
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	resp := &Message{Version: [2]byte{1, 1}, RequestID: req.RequestID, Groups: []Group{{Tag: TagOperationGroup, Attrs: []Attribute{
		Attr("attributes-charset", Charset("utf-8")), Attr("attributes-natural-language", Language("en")),
	}}}}
	op := req.Group(TagOperationGroup)
	if op.String("attributes-charset") != "utf-8" || req.Groups[0].Attrs[1].Name != "attributes-natural-language" {
		resp.Code = StatusClientBadRequest
	} else if f.ippCode != 0 {
		resp.Code = f.ippCode
		resp.Groups[0].Attrs = append(resp.Groups[0].Attrs, Attr("status-message", Text("nope")))
	} else {
		switch req.Code {
		case OpCUPSGetPrinters:
			resp.Groups = append(resp.Groups, f.printer("office", "Office laser"), f.printer("photo", ""))
		case OpCUPSGetDefault:
			resp.Groups = append(resp.Groups, Group{Tag: TagPrinterGroup, Attrs: []Attribute{Attr("printer-name", Name("photo"))}})
		case OpGetPrinterAttributes:
			resp.Groups = append(resp.Groups, f.printer("office", "Office laser"))
		case OpPrintJob:
			if f.formatNo && op.String("document-format") == "application/pdf" {
				resp.Code = StatusClientFormatNotSupported
				break
			}
			resp.Groups = append(resp.Groups, Group{Tag: TagJobGroup, Attrs: []Attribute{
				Attr("job-id", Integer(17)), Attr("job-uri", URI("ipp://localhost/jobs/17")), Attr("job-state", Enum(3))}})
		case OpGetJobAttributes:
			resp.Groups = append(resp.Groups, Group{Tag: TagJobGroup, Attrs: []Attribute{
				Attr("job-state", Enum(9)), Attr("job-state-reasons", Keyword("job-completed-successfully"))}})
		default:
			resp.Code = 0x0501 // server-error-operation-not-supported
		}
	}
	out, err := resp.Encode()
	if err != nil {
		f.t.Error(err)
	}
	w.Header().Set("Content-Type", "application/ipp")
	w.Write(out)
}

func (f *fakeCUPS) printer(name, info string) Group {
	formats := []Value{MimeType("application/octet-stream"), MimeType("application/pdf")}
	if f.noPDF {
		formats = formats[:1]
	}
	attrs := []Attribute{
		Attr("printer-name", Name(name)),
		Attr("printer-uri-supported", URI("ipp://localhost/printers/"+name)),
		Attr("printer-location", Text("2nd floor")),
		Attr("printer-make-and-model", Text("Generic PDF")),
		Attr("printer-state", Enum(3)),
		Attr("printer-is-accepting-jobs", Boolean(true)),
		Attr("document-format-supported", formats...),
		Attr("media-supported", Keyword(MediaA4), Keyword(MediaLetter)),
		Attr("media-default", Keyword(MediaA4)),
		Attr("sides-supported", Keyword(SidesOneSided), Keyword(SidesLongEdge)),
		Attr("print-color-mode-supported", Keyword("monochrome"), Keyword("color")),
		Attr("copies-supported", RangeOf(1, 99)),
	}
	if info != "" {
		attrs = append(attrs, Attr("printer-info", Text(info)))
	}
	return Group{Tag: TagPrinterGroup, Attrs: attrs}
}

func newFake(t *testing.T) (*fakeCUPS, *Client) {
	f := &fakeCUPS{t: t}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := NewClientConfig(Config{Server: strings.TrimPrefix(srv.URL, "http://"), HTTPClient: srv.Client(), User: "alice"})
	return f, c
}

func TestPrinters(t *testing.T) {
	f, c := newFake(t)
	ps, err := c.Printers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 {
		t.Fatalf("printers %+v", ps)
	}
	o, p := ps[0], ps[1]
	if o.Name != "office" || o.DisplayName() != "Office laser" || o.Location != "2nd floor" || o.State != "idle" ||
		!o.Accepting || !o.Color || !o.Duplex || o.MaxCopies != 99 || o.DefaultMedia != MediaA4 || len(o.Media) != 2 || o.Default {
		t.Fatalf("office %+v", o)
	}
	if p.Name != "photo" || p.DisplayName() != "photo" || !p.Default {
		t.Fatalf("photo %+v", p)
	}
	if f.reqs[0].Code != OpCUPSGetPrinters || f.paths[0] != "/" {
		t.Fatal("request")
	}
	if got := f.reqs[0].Group(TagOperationGroup).String("requesting-user-name"); got != "alice" {
		t.Fatalf("user %q", got)
	}
}

func TestPrinterAttributes(t *testing.T) {
	f, c := newFake(t)
	p, err := c.Printer(context.Background(), "office")
	if err != nil || p.Name != "office" || !p.SupportsPDF() {
		t.Fatalf("%+v %v", p, err)
	}
	if f.paths[0] != "/printers/office" || !strings.HasSuffix(f.reqs[0].Group(TagOperationGroup).String("printer-uri"), "/printers/office") {
		t.Fatalf("path %s", f.paths[0])
	}
	if _, err := c.Printer(context.Background(), "a/b"); err == nil {
		t.Fatal("bad name accepted")
	}
}

func TestPrintPDF(t *testing.T) {
	f, c := newFake(t)
	doc := []byte("%PDF-1.7\nhello\n%%EOF\n")
	id, err := c.PrintPDF(context.Background(), "office", doc, JobOptions{
		Name: "My page", Copies: 2, Media: MediaA4, Sides: SidesLongEdge, ColorMode: "monochrome",
		PageRanges: [][2]int{{1, 3}, {5, 5}, {0, 2}},
	})
	if err != nil || id != 17 {
		t.Fatalf("id %d err %v", id, err)
	}
	job := f.reqs[len(f.reqs)-1]
	if job.Code != OpPrintJob || !bytes.Equal(job.Data, doc) {
		t.Fatalf("job:\n%s", job.Dump())
	}
	op, ja := job.Group(TagOperationGroup), job.Group(TagJobGroup)
	if op.String("job-name") != "My page" || op.String("document-format") != "application/pdf" || op.String("requesting-user-name") != "alice" {
		t.Fatalf("op:\n%s", job.Dump())
	}
	if v, _ := ja.Int("copies"); v != 2 || ja.String("media") != MediaA4 || ja.String("sides") != SidesLongEdge ||
		ja.String("print-color-mode") != "monochrome" {
		t.Fatalf("job attrs:\n%s", job.Dump())
	}
	if pr := ja.Get("page-ranges"); pr == nil || len(pr.Values) != 2 || pr.Values[1].Range != [2]int32{5, 5} {
		t.Fatalf("page-ranges:\n%s", job.Dump())
	}
}

func TestPrintPDFFormatFallback(t *testing.T) {
	f, c := newFake(t)
	f.formatNo = true
	if _, err := c.PrintPDF(context.Background(), "office", []byte("%PDF"), JobOptions{}); err != nil {
		t.Fatal(err)
	}
	last := f.reqs[len(f.reqs)-1]
	if last.Group(TagOperationGroup).String("document-format") != "application/octet-stream" {
		t.Fatalf("no fallback:\n%s", last.Dump())
	}
	// a queue that does not list PDF gets octet-stream right away
	f2, c2 := newFake(t)
	f2.noPDF = true
	if _, err := c2.PrintPDF(context.Background(), "office", []byte("%PDF"), JobOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := f2.reqs[len(f2.reqs)-1].Group(TagOperationGroup).String("document-format"); got != "application/octet-stream" {
		t.Fatal(got)
	}
}

func TestJobState(t *testing.T) {
	_, c := newFake(t)
	st, err := c.JobState(context.Background(), "office", 17)
	if err != nil || st.State != "completed" || !st.Done || len(st.Reasons) != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := c.JobState(context.Background(), "office", 0); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestAuthErrors(t *testing.T) {
	f, c := newFake(t)
	f.status = http.StatusUnauthorized
	if _, err := c.PrintPDF(context.Background(), "office", []byte("%PDF"), JobOptions{Format: "application/pdf"}); !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("401: %v", err)
	}
	f.status = 0
	f.ippCode = StatusClientNotAuthorized
	_, err := c.Printer(context.Background(), "office")
	var se *StatusError
	if !errors.Is(err, ErrAuthRequired) || !errors.As(err, &se) || se.Message != "nope" {
		t.Fatalf("ipp not-authorized: %v", err)
	}
	f.ippCode = StatusClientNotFound
	if ps, err := c.Printers(context.Background()); err != nil || len(ps) != 0 {
		t.Fatalf("no printers: %v %v", ps, err)
	}
}

func TestNoServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	addr := l.Addr().String()
	l.Close()
	c := NewClientConfig(Config{Server: addr})
	if _, err := c.Printers(context.Background()); !errors.Is(err, ErrNoServer) {
		t.Fatalf("got %v", err)
	}
}

func TestBadResponses(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"html": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>"))
		},
		"garbage": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/ipp")
			w.Write([]byte{1, 1, 0})
		},
		"wrong id": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/ipp")
			w.Write([]byte{1, 1, 0, 0, 0, 0, 0x99, 0x99, 3})
		},
		"huge": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/ipp")
			w.Write(make([]byte, MaxMessageSize+10))
		},
		"500": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
	} {
		srv := httptest.NewServer(h)
		c := NewClientConfig(Config{Server: strings.TrimPrefix(srv.URL, "http://"), HTTPClient: srv.Client()})
		if _, err := c.Printers(context.Background()); err == nil {
			t.Errorf("%s: no error", name)
		}
		srv.Close()
	}
}

func TestUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "cups.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets:", err)
	}
	f := &fakeCUPS{t: t}
	var host string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host = r.Host
		f.ServeHTTP(w, r)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	c := NewClientConfig(Config{Server: sock, User: "bob"})
	ps, err := c.Printers(context.Background())
	if err != nil || len(ps) != 2 {
		t.Fatalf("%v %v", ps, err)
	}
	if host != "localhost" {
		t.Fatalf("Host %q", host)
	}
	if c.PrinterURI("my printer") != "ipp://localhost/printers/my%20printer" {
		t.Fatal(c.PrinterURI("my printer"))
	}
}

func TestServerFromEnv(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"print.example:632":      "print.example:632",
		"/tmp/x.sock":            "/tmp/x.sock",
		"cups.example/version=1": "cups.example",
		"bad host":               "",
	} {
		t.Setenv("CUPS_SERVER", in)
		if got := serverFromEnv(); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	t.Setenv("CUPS_SERVER", "print.example")
	if c := NewClient(); c.base != "http://print.example:631" || c.host != "print.example:631" {
		t.Errorf("base %s host %s", c.base, c.host)
	}
}
