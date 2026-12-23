package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"browser/agent"
	"browser/engine"
	"browser/mcp"
	"browser/platform"
	"browser/profile"
	"browser/ui"
)

// MCP server mode (see MCP.md): `browser -mcp` speaks the Model Context
// Protocol on stdin/stdout so an AI agent that launched the browser can
// drive it. Headless by default; -headed shows a window.
var (
	mcpMode      = flag.Bool("mcp", false, "run as an MCP server on stdin/stdout for AI agents (see MCP.md); headless unless -headed")
	mcpHeaded    = flag.Bool("headed", false, "-mcp: show a browser window")
	mcpScopes    = flag.String("mcp-scopes", "default", "-mcp: permissions of the agent, comma-separated: default (inspect,interact,eval,storage,storage.write), all, or names: inspect, interact, eval, storage, storage.write, upload, browser_data, all_tabs; -name removes one")
	mcpUploadDir = flag.String("mcp-upload-dir", "", "-mcp: the only folder the agent may upload files from (default: uploads disabled)")
	mcpAllowFile = flag.Bool("mcp-allow-file", false, "-mcp: let the agent open and read file: URLs")
	mcpLog       = flag.String("mcp-log", "", "-mcp: also append the audit log of agent actions to this file")
	mcpOut       = flag.String("mcp-out", "", "-mcp: folder where PDFs and CPU profiles made by the agent are saved")
	mcpQuiet     = flag.Bool("mcp-quiet", false, "-mcp: do not print the audit log to stderr")
)

// runMCP runs the MCP server mode. ok is false when -mcp is not set.
func runMCP(profileDir string, w, h int, dpr float64, scripting bool, target string) (code int, ok bool) {
	if !*mcpMode {
		return 0, false
	}
	// stdout carries the protocol: anything else written there would
	// corrupt it, so the rest of the process gets stderr as stdout
	protoOut := os.Stdout
	os.Stdout = os.Stderr

	scopes, bad := agent.ParseScopes(*mcpScopes)
	if len(bad) > 0 {
		fmt.Fprintf(os.Stderr, "browser: unknown -mcp-scopes entries: %v\n", bad)
		return 2, true
	}
	if *mcpUploadDir != "" {
		abs, err := filepath.Abs(*mcpUploadDir)
		if st, serr := os.Stat(abs); err != nil || serr != nil || !st.IsDir() {
			fmt.Fprintln(os.Stderr, "browser: -mcp-upload-dir must be an existing folder")
			return 2, true
		}
		*mcpUploadDir = abs
		scopes[agent.ScopeUpload] = true
	} else {
		delete(scopes, agent.ScopeUpload)
	}
	if *mcpOut != "" {
		if st, err := os.Stat(*mcpOut); err != nil || !st.IsDir() {
			fmt.Fprintln(os.Stderr, "browser: -mcp-out must be an existing folder")
			return 2, true
		}
	}
	audit := newAuditSink(*mcpLog, *mcpQuiet)
	defer audit.close()

	// the isolated default: a fresh in-memory profile; -profile DIR uses
	// that profile explicitly (cookies, history, ...)
	var prof *profile.Profile
	if profileDir != "" {
		p, err := profile.Open(profile.Options{Dir: profileDir})
		if err != nil {
			fmt.Fprintln(os.Stderr, "browser: cannot open profile:", err)
			return 1, true
		}
		prof = p
	} else {
		prof = profile.OpenInMemory()
		delete(scopes, agent.ScopeBrowserData) // nothing to search in a fresh profile
	}
	defer func() {
		if err := prof.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "browser: saving profile:", err)
		}
	}()
	engine.Verbose = false

	if *mcpHeaded {
		cfg := ui.Config{
			Width: w, Height: h, Scripting: scripting, Home: target, Quiet: true, Profile: prof,
			AgentStdio: &ui.AgentStdioOptions{
				Scopes: scopes, UploadDir: *mcpUploadDir, AllowFile: *mcpAllowFile, OutputDir: *mcpOut,
				OnAudit: audit.write, In: os.Stdin, Out: protoOut,
			},
		}
		var err error
		platform.RunMain(func() { err = ui.Run(cfg) })
		if err != nil {
			fmt.Fprintln(os.Stderr, "browser:", err)
			return 1, true
		}
		return 0, true
	}

	host := agent.NewHeadless(agent.HeadlessConfig{Profile: prof, Width: w, Height: h, DPR: dpr, Scripting: scripting})
	defer closeHostBounded(host)
	ctl := agent.NewController(agent.ControllerConfig{
		Host: host, Mode: agent.Isolated, UploadDir: *mcpUploadDir, AllowFile: *mcpAllowFile,
		OutputDir: *mcpOut, OnAudit: audit.write,
	})
	if target != "" {
		if tabs := host.Tabs(); len(tabs) > 0 {
			if u := ui.ResolveInput(context.Background(), target, "internal", nil, time.Second); u != "" {
				tabs[0].Page.Navigate(u)
			}
		}
	}
	sess := ctl.NewSession("stdio", "stdio client", scopes)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sig:
			cancel()
		case <-ctx.Done():
		}
	}()
	fmt.Fprintf(os.Stderr, "browser: MCP server on stdio (protocol %s; scopes %s; isolated %s profile)\n", mcp.LatestVersion, scopes,
		map[bool]string{true: "in-memory", false: "on-disk"}[profileDir == ""])
	if err := ctl.Server().ServeStdio(ctx, os.Stdin, protoOut, sess); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "browser: mcp:", err)
		return 1, true
	}
	return 0, true
}

func closeHostBounded(h *agent.Headless) {
	done := make(chan struct{})
	go func() {
		h.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

// auditSink writes audit entries to stderr and optionally a log file.
type auditSink struct {
	mu    sync.Mutex
	f     *os.File
	quiet bool
}

func newAuditSink(path string, quiet bool) *auditSink {
	s := &auditSink{quiet: quiet}
	if path != "" {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "browser: -mcp-log:", err)
		} else {
			s.f = f
		}
	}
	return s
}

func (s *auditSink) write(e agent.AuditEntry) {
	line := engine.TerminalSafe(e.String())
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.quiet {
		fmt.Fprintln(os.Stderr, line)
	}
	if s.f != nil {
		fmt.Fprintln(s.f, line)
	}
}

func (s *auditSink) close() {
	if s.f != nil {
		s.f.Close()
	}
}
