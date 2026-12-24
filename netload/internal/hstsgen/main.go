// Command hstsgen builds netload's built-in HSTS preload list
// (hsts_preload.gz) from Chromium's transport_security_state_static.json
// and Ombrine's own additions (hsts_preload.txt). Run it with
// `go generate ./netload`, which fetches the JSON from the Chromium
// source at the revision named in hsts.go; -in also takes a local file.
//
// Kept: every entry with mode "force-https" (and its include_subdomains
// flag), except policy "test" entries. Dropped: pinning-only entries and
// the pinning, expect-CT and test fields. An addition already in
// Chromium's list keeps Chromium's flag.
//
// Output: a gzip stream (fixed header, so the output is reproducible) of
// one line per host, sorted by byte order: the host, followed by " exact"
// when include_subdomains is false. netload binary-searches the inflated
// text directly.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const maxInput = 64 << 20

func main() {
	in := flag.String("in", "", "transport_security_state_static.json: a file, or an https URL (gitiles ?format=TEXT is decoded)")
	curated := flag.String("curated", "hsts_preload.txt", "Ombrine's additions")
	out := flag.String("out", "hsts_preload.gz", "output file")
	comment := flag.String("comment", "", "gzip header comment (provenance)")
	flag.Parse()
	if *in == "" {
		fail(fmt.Errorf("-in is required"))
	}
	raw, err := readInput(*in)
	if err != nil {
		fail(err)
	}
	entries, err := parseChromium(raw)
	if err != nil {
		fail(err)
	}
	nChromium := len(entries)
	cf, err := os.ReadFile(*curated)
	if err != nil {
		fail(err)
	}
	added := 0
	for host, sub := range parseCurated(cf) {
		if _, ok := entries[host]; !ok {
			entries[host] = sub
			added++
		}
	}
	names := make([]string, 0, len(entries))
	for h := range entries {
		names = append(names, h)
	}
	sort.Strings(names)
	var text bytes.Buffer
	for _, h := range names {
		text.WriteString(h)
		if !entries[h] {
			text.WriteString(" exact")
		}
		text.WriteByte('\n')
	}
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	zw.Header = gzip.Header{Comment: *comment, ModTime: time.Time{}, OS: 255}
	zw.Write(text.Bytes())
	if err := zw.Close(); err != nil {
		fail(err)
	}
	if err := os.WriteFile(*out, gz.Bytes(), 0o644); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "hstsgen: %d hosts (%d from Chromium, %d additions), %d bytes text, %d bytes gzip\n",
		len(names), nChromium, added, text.Len(), gz.Len())
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "hstsgen:", err)
	os.Exit(1)
}

func readInput(in string) ([]byte, error) {
	if !strings.HasPrefix(in, "https://") {
		return os.ReadFile(in)
	}
	resp, err := http.Get(in)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", in, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxInput))
	if err != nil {
		return nil, err
	}
	if strings.Contains(in, "format=TEXT") {
		return base64.StdEncoding.DecodeString(string(bytes.TrimSpace(b)))
	}
	return b, nil
}

// stripComments removes // comments outside JSON strings.
func stripComments(b []byte) []byte {
	out := make([]byte, 0, len(b))
	inStr, esc := false, false
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case inStr:
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			for i < len(b) && b[i] != '\n' {
				i++
			}
			if i < len(b) {
				out = append(out, '\n')
			}
			continue
		}
		out = append(out, c)
	}
	return out
}

func parseChromium(raw []byte) (map[string]bool, error) {
	var doc struct {
		Entries []struct {
			Name              string `json:"name"`
			Policy            string `json:"policy"`
			Mode              string `json:"mode"`
			IncludeSubdomains bool   `json:"include_subdomains"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(stripComments(raw), &doc); err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, e := range doc.Entries {
		if e.Mode != "force-https" || e.Policy == "test" {
			continue
		}
		h := strings.TrimSuffix(strings.ToLower(e.Name), ".")
		if !validHost(h) {
			return nil, fmt.Errorf("unexpected host name %q", e.Name)
		}
		m[h] = e.IncludeSubdomains
	}
	if len(m) < 1000 {
		return nil, fmt.Errorf("only %d force-https entries: not the preload list?", len(m))
	}
	return m, nil
}

func parseCurated(b []byte) map[string]bool {
	m := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Fields(line)
		h := strings.TrimSuffix(strings.ToLower(f[0]), ".")
		if !validHost(h) {
			fail(fmt.Errorf("%s: bad host %q", "curated", f[0]))
		}
		m[h] = len(f) > 1 && f[1] == "include_subdomains"
	}
	return m
}

// validHost accepts the host names the list may hold (lower-case LDH
// labels, underscores, dots): nothing that could break the line format.
func validHost(h string) bool {
	if h == "" || len(h) > 253 || h[0] == '.' || strings.Contains(h, "..") {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_') {
			return false
		}
	}
	return true
}
