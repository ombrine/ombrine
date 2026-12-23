package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeProbe(t *testing.T, dir, name string, pf *probeFile) string {
	t.Helper()
	b, err := marshalProbe(pf)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDiff(t *testing.T) {
	dir := t.TempDir()
	a := &probeFile{ProbeVersion: 1, Browser: "HeadlessChrome/156", Answers: map[string]any{
		"iface.RTCRtpSender": map[string]any{"proto": []any{"getParameters", "createEncodedStreams", "setParameters"}, "length": 0.0, "parent": "Object"},
		"errors":             map[string]any{"candidateEmptyInit": "TypeError: x", "dcSendConnecting": "InvalidStateError: y"},
		"offer.sdp":          []any{"v=0", "o=- <sess> 2 IN IP4 127.0.0.1"},
		"only.a":             true,
	}}
	b := &probeFile{ProbeVersion: 1, Browser: "browser-go", Answers: map[string]any{
		"iface.RTCRtpSender": map[string]any{"proto": []any{"getParameters", "setParameters", "extraThing"}, "length": 0.0, "parent": "Object"},
		"errors":             map[string]any{"candidateEmptyInit": "TypeError: x", "dcSendConnecting": "OperationError: y"},
		"offer.sdp":          []any{"v=0", "o=- <sess> 1 IN IP4 127.0.0.1"},
		"only.b":             1.0,
	}}
	pa, pb := writeProbe(t, dir, "a.json", a), writeProbe(t, dir, "b.json", b)
	var out bytes.Buffer
	n, err := diffFiles(pa, pb, &out)
	if err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"- answers.iface.RTCRtpSender.proto: createEncodedStreams",
		"+ answers.iface.RTCRtpSender.proto: extraThing",
		`~ answers.errors.dcSendConnecting: a="InvalidStateError: y" b="OperationError: y"`,
		`~ answers.offer.sdp[1]:`,
		"- answers.only.a",
		"+ answers.only.b",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diff output lacks %q:\n%s", want, got)
		}
	}
	if n != 6 {
		t.Errorf("%d differences, want 6:\n%s", n, got)
	}
	out.Reset()
	if n, err := diffFiles(pa, pa, &out); err != nil || n != 0 {
		t.Fatalf("self diff: %d %v\n%s", n, err, out.String())
	}
}

func TestProbePage(t *testing.T) {
	for _, want := range []string{"window.__probeDone = true", "PROBE_VERSION", "normSDP", "whereby.canPlayType"} {
		if !bytes.Contains(probePage, []byte(want)) {
			t.Errorf("probe page lacks %q", want)
		}
	}
	// ES2020-only syntax our engine may lack must not appear.
	for _, bad := range []string{"?.", "??"} {
		if bytes.Contains(probePage, []byte(bad)) {
			t.Errorf("probe page uses %q", bad)
		}
	}
	b1, _ := marshalProbe(&probeFile{Answers: map[string]any{"b": 1.0, "a": map[string]any{"z": 1.0, "y": 2.0}}})
	if !strings.Contains(string(b1), "\"a\": {\n      \"y\": 2,\n      \"z\": 1\n    },\n    \"b\": 1") {
		t.Fatalf("unsorted output:\n%s", b1)
	}
}
