//go:build linux

package oracle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

const corpusDir = "../../testdata/oracle"

func tmpRoot(t *testing.T) string {
	if d := DefaultProfileRoot(); d != "" {
		return d
	}
	return t.TempDir()
}

// TestCorpusLoads validates every spec (no Chromium needed).
func TestCorpusLoads(t *testing.T) {
	cases, err := LoadCorpus(corpusDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) < 200 {
		t.Errorf("corpus has %d cases, want at least 200", len(cases))
	}
	for _, c := range cases {
		if !bytes.Contains(bytes.ToLower(c.HTML[:min(len(c.HTML), 200)]), []byte("<!doctype")) && !strings.Contains(c.Name, "quirks") {
			t.Errorf("%s: no doctype (quirks mode only in cases named *quirks*)", c.Name)
		}
	}
}

func TestWebSocketFraming(t *testing.T) {
	for _, n := range []int{0, 5, 125, 126, 65535, 65536, 200000} {
		payload := bytes.Repeat([]byte("x"), n)
		var buf bytes.Buffer
		if err := writeFrameTo(&buf, 1, payload, true); err != nil {
			t.Fatal(err)
		}
		got, err := readMessage(&buf, nil)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("n=%d: roundtrip failed: %v", n, err)
		}
	}
	// fragmented message with an interleaved ping
	var buf bytes.Buffer
	buf.Write([]byte{0x01, 3, 'a', 'b', 'c'}) // text, not fin
	buf.Write([]byte{0x89, 1, 'p'})           // ping
	buf.Write([]byte{0x80, 2, 'd', 'e'})      // continuation, fin
	var pongs int
	got, err := readMessage(&buf, func(op byte, p []byte) error {
		if op == 0xA {
			pongs++
		}
		return nil
	})
	if err != nil || string(got) != "abcde" || pongs != 1 {
		t.Fatalf("fragmented: %q %v pongs=%d", got, err, pongs)
	}
	if wsAccept("dGhlIHNhbXBsZSBub25jZQ==") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatal("bad accept key")
	}
}

func TestNormalize(t *testing.T) {
	if got := normCSS("  rgba(0,  0, 0, 0.333333) "); got != "rgba(0, 0, 0, 0.33)" {
		t.Errorf("normCSS = %q", got)
	}
	if got := normCSS("1.5e-07px"); got != "0px" {
		t.Errorf("normCSS exp = %q", got)
	}
	if !jsonEqual(normRect([]any{0.5, 10.4999, 3.333, -0.2}, 1), []any{1.0, 10.0, 3.0, 0.0}) {
		t.Errorf("normRect = %v", normRect([]any{0.5, 10.4999, 3.333, -0.2}, 1))
	}
	if !jsonEqual(normRect([]any{0.125, 10.33333, 3.336, 0.0}, 0.01), []any{0.13, 10.33, 3.34, 0.0}) {
		t.Errorf("normRect 0.01 = %v", normRect([]any{0.125, 10.33333, 3.336, 0.0}, 0.01))
	}
	if jsonEqual([]any{1.0}, []any{true}) || jsonEqual(map[string]any{"a": 1.0}, map[string]any{"b": 1.0}) || !jsonEqual(nil, nil) {
		t.Error("jsonEqual type strictness")
	}
}

func TestInjectMonitor(t *testing.T) {
	out := string(injectMonitor([]byte("<!DOCTYPE html>\n<p>x")))
	if !strings.HasPrefix(out, "<!DOCTYPE html><script>") {
		t.Errorf("monitor not after doctype: %.40q", out)
	}
	out = string(injectMonitor([]byte("<p>quirks")))
	if !strings.HasPrefix(out, "<script>") {
		t.Errorf("monitor not at start: %.40q", out)
	}
	out = string(injectMonitorNonce([]byte("<!doctype html><p>x"), true))
	if !strings.HasPrefix(out, `<!doctype html><script nonce="oracle-monitor">(function(){`) {
		t.Errorf("nonce'd monitor: %.60q", out)
	}
}

func TestPixelCompare(t *testing.T) {
	a := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for i := range a.Pix {
		a.Pix[i] = 255
	}
	b := cloneImg(a)
	if d := comparePixels(a, b, DefaultThreshold); !d.OK || d.Mean != 0 {
		t.Fatalf("identical: %v", d)
	}
	for x := 0; x < 100; x++ { // one full row: exactly 1% bad → fails (strict <)
		b.SetRGBA(x, 0, color.RGBA{0, 0, 0, 255})
	}
	if d := comparePixels(a, b, DefaultThreshold); d.OK {
		t.Fatalf("1%% bad pixels passed: %v", d)
	}
	if got := paintBBox(b, "#000000"); !jsonEqual(got, []any{0.0, 0.0, 100.0, 1.0}) {
		t.Fatalf("paintBBox = %v", got)
	}
}

func needChromium(t *testing.T) string {
	exe := FindChromium()
	if exe == "" {
		t.Skip("chromium not installed")
	}
	if testing.Short() {
		t.Skip("oracle runs Chromium; skipped with -short")
	}
	if os.Getenv("BROWSER_ORACLE") == "" {
		t.Skip("oracle runs Chromium (~1 min); set BROWSER_ORACLE=1 to run")
	}
	return exe
}

// TestOracleSelfTest proves error detection and scoring on both engines.
func TestOracleSelfTest(t *testing.T) {
	exe := needChromium(t)
	ch, err := LaunchChrome(exe, tmpRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	profile := ch.Profile()
	srv := NewServer(corpusDir)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	lines, err := SelfTest(ctx, chromeRef{ch}, srv)
	for _, l := range lines {
		t.Log(l)
	}
	if err == nil {
		err = viewportChecks(ctx, chromeRef{ch}, srv, true)
	}
	ch.Close()
	if err != nil {
		t.Fatal(err)
	}
	if n := LiveProcesses(profile); n != 0 {
		t.Fatalf("%d chromium processes leaked", n)
	}
	if _, err := os.Stat(profile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("profile %s not removed: %v", profile, err)
	}
}

// TestOracle runs the whole corpus (or $ORACLE_FILTER). It fails on FAIL,
// XPASS and harness errors; XFAILs are known engine bugs.
func TestOracle(t *testing.T) {
	exe := needChromium(t)
	var re *regexp.Regexp
	if f := os.Getenv("ORACLE_FILTER"); f != "" {
		re = regexp.MustCompile(f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rep, err := Run(ctx, Options{Corpus: corpusDir, Filter: re, Chrome: exe, TmpRoot: tmpRoot(t)})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	rep.WriteText(&buf, false)
	t.Log("\n" + buf.String())
	if !rep.OK() {
		t.Fatalf("oracle: %d fail, %d xpass, %d error (see log)", rep.Totals.Fail, rep.Totals.XPass, rep.Totals.Error)
	}
}

func TestStepValidation(t *testing.T) {
	good := []Step{
		{Do: "click", Sel: "#a"}, {Do: "move", At: []float64{1, 2}}, {Do: "wheel", Sel: "#s", DY: 10},
		{Do: "type", Text: "Hello, World!"}, {Do: "key", Key: "Enter", Mods: []string{"Control"}},
		{Do: "tab", N: 3}, {Do: "frames", N: 2}, {Do: "wait", Ms: 10}, {Do: "until", Cond: "1"},
		{Do: "insert", Text: "héllo"}, {Do: "click", Sel: "#b", Frame: "iframe"},
	}
	for _, s := range good {
		if err := s.validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	bad := []Step{
		{Do: "click"}, {Do: "wheel", Sel: "#s"}, {Do: "type", Text: "héllo"}, {Do: "key", Key: "Hyper"},
		{Do: "frames"}, {Do: "wait", Ms: 99999}, {Do: "fly"}, {Do: "click", Sel: "#a", Mods: []string{"Super"}},
		{Do: "click", At: []float64{1}}, {Do: "click", Frame: "iframe", At: []float64{1, 2}},
	}
	for _, s := range bad {
		if err := s.validate(); err == nil {
			t.Errorf("%+v: accepted", s)
		}
	}
	// a shifted character holds Shift; a click is move, down, up
	var ps pointerState
	acts := expandStep(&Step{Do: "type", Text: "A!"}, 0, 0, &ps)
	var kinds []string
	for _, a := range acts {
		kinds = append(kinds, a.Kind+":"+a.Key.Key)
	}
	if got := strings.Join(kinds, " "); got != "keydown:Shift keydown:A keyup:A keyup:Shift keydown:Shift keydown:! keyup:! keyup:Shift" {
		t.Errorf("type A!: %s", got)
	}
	acts = expandStep(&Step{Do: "dblclick"}, 5, 6, &ps)
	kinds = kinds[:0]
	for _, a := range acts {
		kinds = append(kinds, fmt.Sprintf("%s%d", a.Kind, a.ClickCount))
	}
	if got := strings.Join(kinds, " "); got != "move0 down1 up1 down2 up2" {
		t.Errorf("dblclick: %s", got)
	}
}
