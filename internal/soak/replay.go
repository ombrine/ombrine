//go:build linux

package soak

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"browser/internal/perfbench"
	"browser/netload"
)

// The replay server runs in its own process (Serve, `soak serve`), so that
// the archives it holds in memory (hundreds of MB) never count in the
// measured browser's heap or resident size. It writes a small JSON file
// with its addresses; `soak run -replay FILE` routes every request of the
// browser there.

// ReplayInfo is the file Serve writes.
type ReplayInfo struct {
	TLSAddr  string   `json:"tls_addr"`
	HTTPAddr string   `json:"http_addr"`
	CADir    string   `json:"ca_dir"`
	Archives []string `json:"archives"`
	Entries  int      `json:"entries"`
	Pid      int      `json:"pid"`
}

// MergeArchives loads the named archives of dir (all of them when names
// is empty) into one: the first archive that has a URL wins.
func MergeArchives(dir string, names []string) (*perfbench.Archive, []string, error) {
	if len(names) == 0 {
		names = perfbench.ListArchives(dir)
	}
	sort.Strings(names)
	all := &perfbench.Archive{Site: "soak", Recorded: time.Now()}
	var used []string
	for _, n := range names {
		a, err := perfbench.LoadArchive(perfbench.ArchivePath(dir, n))
		if err != nil {
			return nil, nil, fmt.Errorf("archive %s: %w", n, err)
		}
		for _, e := range a.Entries {
			all.Add(e)
		}
		used = append(used, n)
	}
	if len(used) == 0 {
		return nil, nil, fmt.Errorf("no archives in %s", dir)
	}
	return all, used, nil
}

// Serve serves the merged archives until ctx ends, after writing info to
// infoPath.
func Serve(ctx context.Context, archiveDir, caDir, infoPath string, names []string, logf func(string, ...any)) error {
	a, used, err := MergeArchives(archiveDir, names)
	if err != nil {
		return err
	}
	ca, err := perfbench.LoadOrCreateCA(caDir)
	if err != nil {
		return err
	}
	srv, err := perfbench.NewServer(a, ca)
	if err != nil {
		return err
	}
	defer srv.Close()
	srv.SetMode(perfbench.ModeReplay, "")
	info := ReplayInfo{TLSAddr: srv.TLSAddr(), HTTPAddr: srv.HTTPAddr(), CADir: caDir, Archives: used, Entries: a.Len(), Pid: os.Getpid()}
	if err := writeJSONFile(infoPath, info); err != nil {
		return err
	}
	logf("replay: %d archives, %d entries, %d MB; https %s, http %s", len(used), a.Len(), a.Bytes()>>20, info.TLSAddr, info.HTTPAddr)
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			st := srv.ResetStats()
			logf("replay: stopping; last period %d requests, %d misses", st.Requests, st.Misses)
			return nil
		case <-t.C:
			st := srv.ResetStats()
			logf("replay: %d requests, %d misses in 10 min (first misses: %s)", st.Requests, st.Misses, strings.Join(firstN(st.Missed, 5), " "))
		}
	}
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// LoadReplayInfo reads a file written by Serve.
func LoadReplayInfo(path string) (ReplayInfo, error) {
	var ri ReplayInfo
	b, err := os.ReadFile(path)
	if err != nil {
		return ri, err
	}
	return ri, json.Unmarshal(b, &ri)
}

// ReplayClient returns an HTTP client that sends every connection to the
// replay server (https to its TLS port, port 80 to its HTTP port) and
// trusts its CA.
func ReplayClient(ri ReplayInfo) (*http.Client, error) {
	ca, err := perfbench.LoadOrCreateCA(ri.CADir)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			target := ri.TLSAddr
			if _, port, _ := net.SplitHostPort(addr); port == "80" {
				target = ri.HTTPAddr
			}
			// (the sanctioned dialer: a literal loopback address, so
			// no resolver is involved)
			return netload.DialContext(ctx, "tcp", target)
		},
		TLSClientConfig:        &tls.Config{RootCAs: ca.Pool(), MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:      true,
		DisableCompression:     true,
		MaxIdleConnsPerHost:    6,
		MaxResponseHeaderBytes: 256 << 10,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  30 * time.Second,
		IdleConnTimeout:        90 * time.Second,
	}
	return &http.Client{Transport: tr}, nil
}

// ChromeArgs are the Chromium flags that send every connection to the
// replay server. Unlike perfbench, site isolation stays on: the
// comparison is with Chromium as people run it.
func (ri ReplayInfo) ChromeArgs() []string {
	_, tp, _ := net.SplitHostPort(ri.TLSAddr)
	_, hp, _ := net.SplitHostPort(ri.HTTPAddr)
	return []string{
		fmt.Sprintf("--host-resolver-rules=MAP *:443 127.0.0.1:%s,MAP *:80 127.0.0.1:%s,MAP * ~NOTFOUND,EXCLUDE localhost", tp, hp),
		"--ignore-certificate-errors",
		"--disable-quic",
		"--disable-component-update",
		"--no-pings",
		"--disable-features=Translate,MediaRouter,OptimizationHints,AutofillServerCommunication,HttpsUpgrades,HttpsFirstBalancedModeAutoEnable",
	}
}

func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
