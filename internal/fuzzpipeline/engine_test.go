package fuzzpipeline

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/internal/fuzzcheck"
	"browser/netload"
)

// failTransport refuses every HTTP request: fuzzed pages must never reach
// the network.
type failTransport struct{}

func (failTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("fuzz: network disabled")
}

var engineHandSeeds = []string{
	`<script>document.write("<p>"+1+"</p><script>document.write('<b>x</b>')<\/script>")</script><p>after`,
	`<div id=a></div><script>let d=document.getElementById('a');for(let i=0;i<50;i++){d=d.appendChild(document.createElement('div'));d.style.cssText='display:flex;padding:1px'}</script>`,
	`<style>@keyframes k{to{transform:rotate(1turn)}}div{animation:k 1s infinite}</style><div>spin</div><script>requestAnimationFrame(function f(){document.body.style.width=(Math.random()*300)+'px'})</script>`,
	`<canvas id=c width=50 height=50></canvas><script>let x=c.getContext('2d');x.filter='blur(3px)';x.font='20px serif';x.fillText('hi',5,30);x.arc(25,25,20,0,7);x.fill()</script>`,
	`<template id=t><slot></slot><b>s</b></template><div id=h>light</div><script>h.attachShadow({mode:'open'}).append(t.content.cloneNode(true))</script>`,
	`<svg width=50 height=50><circle r=10 cx=20 cy=20><animate attributeName=r values="1;20" dur="1s" repeatCount=indefinite /></circle></svg>`,
	`<iframe srcdoc="<p>inner<script>parent.document.title='x'</script>"></iframe><script>setTimeout(()=>document.body.innerHTML+='<table><td>t',0)</script>`,
	`<input id=i value=abc><script>i.focus();i.setSelectionRange(1,2);document.execCommand&&document.execCommand('bold')</script>`,
}

func engineSeeds(f *testing.F) {
	for _, s := range engineHandSeeds {
		f.Add(s)
	}
	if fl := flag.Lookup("test.fuzz"); fl == nil || fl.Value.String() == "" {
		return // plain go test: hand seeds only (pages can take ~1s each)
	}
	for _, dir := range []string{"js", "dom", "canvas", "css", "sites"} {
		m, _ := filepath.Glob("../../testdata/oracle/" + dir + "/*.html")
		for _, p := range m {
			b, err := os.ReadFile(p)
			if err != nil || len(b) > 16<<10 || strings.Contains(string(b), "Socket") {
				continue
			}
			f.Add(string(b))
		}
	}
}

func runPage(src string) {
	ld := netload.NewLoader()
	ld.Client = &http.Client{Transport: failTransport{}}
	ld.FilePolicy = func(*netload.Request) bool { return false }
	p := engine.NewPage(engine.Config{
		Width: 320, Height: 240, Loader: ld, Fonts: res.DB,
		ScriptingEnabled: true, ScriptTimeLimit: 250 * time.Millisecond, NoTileCache: true,
	})
	defer p.Close()
	p.Navigate("data:text/html;base64," + base64.StdEncoding.EncodeToString([]byte(src)))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _ = p.Screenshot(ctx) // timeouts are fine (animations keep pages busy)
}

// FuzzEnginePage loads a whole document with scripting enabled through the
// engine (parse, script, style, layout, paint) with the network disabled.
// It only flags process-level failures: unrecovered panics, hangs past the
// fuzzcheck hard limit, heap blowups, and iterations slower than 4s (each
// page gets a 1s screenshot budget and 250ms per script task).
func FuzzEnginePage(f *testing.F) {
	engineSeeds(f)
	f.Fuzz(func(t *testing.T, src string) {
		// WebSocket dials directly (not through the loader): keep it out.
		if len(src) > 32<<10 || strings.Contains(src, "Socket") {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Slow: 4 * time.Second}, func() { runPage(src) }, src)
	})
}
