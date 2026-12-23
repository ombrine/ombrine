package engine

import (
	"context"
	"image"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/internal/origin"
	"browser/netload"
	"browser/webapi"
)

var (
	fuzzPagesOnce sync.Once
	fuzzPages     [2]*Page // [scripting]
)

// fuzzPage returns a long-lived about:blank page (one per scripting mode)
// shared by every iteration of a fuzz worker.
func fuzzPage(t *testing.T, scripting bool) *Page {
	fuzzPagesOnce.Do(func() {
		old := windowFactory
		windowFactory = newStubWindow
		defer func() { windowFactory = old }()
		for i := range fuzzPages {
			p := NewPage(Config{Width: 800, Height: 600, ScriptingEnabled: i == 1,
				ScriptTimeLimit: time.Second, OnFrame: func(*image.RGBA, image.Rectangle) {}})
			p.Navigate("about:blank")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			p.WaitIdle(ctx)
			cancel()
			fuzzPages[i] = p
		}
	})
	i := 0
	if scripting {
		i = 1
	}
	return fuzzPages[i]
}

// fuzzScan runs the preload scanner over markup split into pieces and
// returns the fetches it would start.
func fuzzScan(d *Doc, markup string, pieces int) []string {
	var got []string
	base, _ := url.Parse("https://a.test/dir/page.html")
	sc := &preloadScanner{base: base}
	sc.start = func(u *url.URL, dest netload.Destination, cors webapi.CORSSetting, prio int, ref string) bool {
		got = append(got, dest.String()+" "+u.String()+" "+ref)
		return true
	}
	if pieces <= 1 {
		d.ds.scanPreloads(sc, markup, 0, true)
		return got
	}
	pos := 0
	for i := 1; i <= pieces; i++ {
		end := len(markup) * i / pieces
		pos = d.ds.scanPreloads(sc, markup[:end], pos, i == pieces)
		if pos < 0 || pos > end {
			panic("scanPreloads resumed outside the text")
		}
	}
	return got
}

// FuzzPreloadScan feeds arbitrary markup to the speculative preload
// scanner, whole and streamed in pieces. It must stay linear and never
// panic. With FUZZ_PRELOAD_DIFF=1 the whole and streamed scans must also
// request the same resources (budgets aside, they normally agree).
func FuzzPreloadScan(f *testing.F) { fuzzPreloadScan(f, os.Getenv("FUZZ_PRELOAD_DIFF") == "1") }

// FuzzPreloadScanDiff is FuzzPreloadScan with the whole-vs-streamed
// differential check always on.
func FuzzPreloadScanDiff(f *testing.F) { fuzzPreloadScan(f, true) }

func fuzzPreloadScan(f *testing.F, diff bool) {
	for _, s := range []string{
		`<img src=a.png srcset="b.png 2x, c.png 300w" sizes="50vw"><base href="/sub/"><script src=x.js async></script>`,
		`<picture><source srcset=s.webp type=image/webp media="(min-width:10px)"><img src=f.jpg></picture>`,
		`<link rel=stylesheet href=s.css media=print><link rel=preload as=font href=f.woff2 crossorigin type=font/woff2>`,
		`<svg><image href=i.png /><foreignObject><img src=in.png></foreignObject></svg><math><mi><img src=m.png>`,
		`<template><img src=t.png></template><noscript><img src=n.png></noscript><textarea><img src=ta.png></textarea>`,
		`<meta name=referrer content=origin><img src=r.png referrerpolicy=no-referrer><meta http-equiv=content-security-policy content="img-src 'none'"><img src=z.png>`,
		`<script type=module src=m.js></script><script nomodule src=n.js></script><script type=importmap>{}</script><video poster=p.png><input type=image src=b.png>`,
		`<!--<img src=c.png>--><script><!--<script>document.write('<img src=w.png>')</script>--></script><plaintext><img src=p.png>`,
	} {
		f.Add(s, uint8(7))
	}
	f.Fuzz(func(t *testing.T, src string, pieces uint8) {
		if len(src) > 1<<18 {
			return
		}
		p := fuzzPage(t, pieces&0x80 != 0)
		n := int(pieces&0x3f) + 1
		fuzzcheck.Run(t, func() {
			var whole, streamed []string
			ok := p.Do(context.Background(), func(d *Doc) {
				whole = fuzzScan(d, src, 1)
				streamed = fuzzScan(d, src, n)
			})
			if !ok {
				t.Fatal("page loop not available")
			}
			if diff && !reflect.DeepEqual(whole, streamed) && len(whole)+len(streamed) > 0 {
				t.Errorf("whole vs %d pieces differ:\nwhole    %q\nstreamed %q", n, whole, streamed)
			}
		}, src, pieces)
	})
}

// FuzzFramePolicy checks the frame-ancestors / X-Frame-Options decision
// (the only CSP directive enforced by the engine) on arbitrary header
// values and origins. Besides not panicking: a policy of exactly
// "frame-ancestors 'none'" always blocks, and "X-Frame-Options: DENY"
// always blocks when no frame-ancestors directive is present.
func FuzzFramePolicy(f *testing.F) {
	f.Add("frame-ancestors 'self' https://*.example.com:*", "", "https://a.test/", "https://b.example.com/")
	f.Add("default-src 'none'; frame-ancestors https: 'self'", "SAMEORIGIN", "http://a.test/", "https://a.test/")
	f.Add("frame-ancestors *, frame-ancestors 'none'", "deny", "https://a.test:8443/x", "data:text/html,x")
	f.Add("script-src 'nonce-abc'", "ALLOW-FROM https://a.test", "file:///x", "about:blank")
	f.Add("frame-ancestors http://a.test:80/path/", "sameorigin, deny", "https://a.test/", "https://a.test:443/")
	f.Fuzz(func(t *testing.T, csp, xfo, docURL, ancestorURL string) {
		if len(csp)+len(xfo)+len(docURL)+len(ancestorURL) > 1<<16 {
			return
		}
		u, err := url.Parse(docURL)
		if err != nil {
			u, _ = url.Parse("https://a.test/")
		}
		var ao origin.Origin
		if au, err := url.Parse(ancestorURL); err == nil {
			ao = origin.FromURL(au)
		} else {
			ao = origin.NewOpaque()
		}
		grand := &docState{org: origin.FromURL(u)}
		parent := &docState{org: ao, parent: grand}
		h := http.Header{}
		if csp != "" {
			h["Content-Security-Policy"] = strings.Split(csp, "\n")
		}
		if xfo != "" {
			h["X-Frame-Options"] = []string{xfo}
		}
		fuzzcheck.Run(t, func() {
			frameAllowed(&netload.Response{Header: h}, parent, u)

			h2 := h.Clone()
			h2["Content-Security-Policy"] = append([]string{"frame-ancestors 'none'"}, h2["Content-Security-Policy"]...)
			if frameAllowed(&netload.Response{Header: h2}, parent, u) {
				t.Errorf("frame-ancestors 'none' allowed framing (csp %q, ancestor %v)", csp, ao)
			}
			h3 := http.Header{"X-Frame-Options": {"DENY"}}
			for _, v := range h["Content-Security-Policy"] {
				if !strings.Contains(strings.ToLower(v), "frame-ancestors") {
					h3.Add("Content-Security-Policy", v)
				}
			}
			if frameAllowed(&netload.Response{Header: h3}, parent, u) {
				t.Errorf("X-Frame-Options: DENY allowed framing (csp %q)", h3["Content-Security-Policy"])
			}
		}, csp, xfo, docURL, ancestorURL)
	})
}
