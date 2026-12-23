package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"browser/internal/rtctest/chromium"
)

//go:embed probe.html
var probePage []byte

// maxProbeFile bounds probe JSON files read by -diff.
const maxProbeFile = 16 << 20

// probeFile is the format of testdata/rtc/probes/*.json.
type probeFile struct {
	ProbeVersion int            `json:"probeVersion"`
	Browser      string         `json:"browser"`   // e.g. "HeadlessChrome/156.0.7631.0" or "browser-go"
	UserAgent    string         `json:"userAgent"` // navigator.userAgent seen by the page
	Answers      map[string]any `json:"answers"`
}

func probeHandler() http.Handler {
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(probePage)
	}
	mux.HandleFunc("/probe.html", page)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		page(w, r)
	})
	return mux
}

func probeMain(args []string) (int, error) {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	out := fs.String("out", "testdata/rtc/probes/chromium.json", "output file")
	exe := fs.String("chrome", "", "Chromium executable (default: $CHROME or chromium on $PATH)")
	serve := fs.String("serve", "", "only serve the probe page on this address")
	diff := fs.Bool("diff", false, "compare two probe files: -diff a.json b.json")
	timeout := fs.Duration("timeout", 90*time.Second, "time limit for the probe page")
	if err := fs.Parse(args); err != nil {
		return 2, nil
	}
	if *diff {
		if fs.NArg() != 2 {
			return 2, errors.New("probe -diff needs two files")
		}
		n, err := diffFiles(fs.Arg(0), fs.Arg(1), os.Stdout)
		if err != nil {
			return 1, err
		}
		if n > 0 {
			return 1, nil
		}
		return 0, nil
	}
	if *serve != "" {
		fmt.Fprintf(os.Stderr, "serving http://%s/probe.html\n", *serve)
		srv := &http.Server{Addr: *serve, Handler: probeHandler(), ReadHeaderTimeout: 10 * time.Second}
		return 1, srv.ListenAndServe()
	}
	pf, err := runProbe(*exe, *timeout)
	if err != nil {
		return 1, err
	}
	b, err := marshalProbe(pf)
	if err != nil {
		return 1, err
	}
	if dir := filepath.Dir(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 1, err
		}
	}
	if err := os.WriteFile(*out, b, 0o644); err != nil {
		return 1, err
	}
	fmt.Printf("%s: %d answers from %s\n", *out, len(pf.Answers), pf.Browser)
	return 0, nil
}

// runProbe loads the probe page in Chromium and returns its answers.
func runProbe(exe string, timeout time.Duration) (*probeFile, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: probeHandler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	defer srv.Close()

	b, err := chromium.Launch(chromium.Options{Exe: exe})
	if err != nil {
		return nil, err
	}
	defer b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout+30*time.Second)
	defer cancel()
	p, err := b.OpenPeer(ctx, "http://"+ln.Addr().String()+"/probe.html")
	if err != nil {
		return nil, err
	}
	defer p.Close()
	if err := p.WaitFor(ctx, "window.__probeDone === true", timeout); err != nil {
		return nil, err
	}
	raw, err := p.EvalJSON(ctx, "window.__probeResult")
	if err != nil {
		return nil, err
	}
	var res struct {
		Version   int            `json:"version"`
		UserAgent string         `json:"userAgent"`
		Answers   map[string]any `json:"answers"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("probe result: %w", err)
	}
	return &probeFile{ProbeVersion: res.Version, Browser: b.Version(), UserAgent: res.UserAgent, Answers: res.Answers}, nil
}

// marshalProbe writes pf with sorted keys and two-space indentation.
func marshalProbe(pf *probeFile) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(pf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readProbe(path string) (*probeFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > maxProbeFile {
		return nil, fmt.Errorf("%s: %d bytes exceeds %d", path, st.Size(), maxProbeFile)
	}
	var pf probeFile
	dec := json.NewDecoder(f)
	if err := dec.Decode(&pf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &pf, nil
}
