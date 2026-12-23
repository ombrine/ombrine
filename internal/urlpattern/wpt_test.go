package urlpattern

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"browser/internal/whatwgurl"
)

// TestWPTData runs WPT's urlpattern/resources/urlpatterntestdata.json
// (and the compare / generate data files) when a WPT checkout exists
// ($BROWSER_WPT or ~/.cache/wpt), mirroring resources/urlpatterntests.js.

func wptDir(t *testing.T) string {
	dir := os.Getenv("BROWSER_WPT")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".cache", "wpt")
	}
	dir = filepath.Join(dir, "urlpattern", "resources")
	if _, err := os.Stat(filepath.Join(dir, "urlpatterntestdata.json")); err != nil {
		t.Skip("no WPT checkout (set BROWSER_WPT)")
	}
	return dir
}

func loadJSON(t *testing.T, path string, v any) {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

type wptEntry struct {
	Pattern       []any    `json:"pattern"`
	Inputs        []any    `json:"inputs"`
	ExpectedObj   any      `json:"expected_obj"`
	ExpectedMatch any      `json:"expected_match"`
	ExactlyEmpty  []string `json:"exactly_empty_components"`
}

func toInit(m map[string]any) Init {
	in := Init{}
	for _, k := range InitMembers {
		if v, ok := m[k]; ok {
			in[k] = fmt.Sprint(v)
		}
	}
	return in
}

// construct emulates `new URLPattern(...args)` overload resolution.
func construct(args []any) (*Pattern, error) {
	var input any = map[string]any{}
	if len(args) > 0 {
		input = args[0]
	}
	var opts Options
	base, hasBase := "", false
	readOpts := func(v any) error {
		m, ok := v.(map[string]any)
		if !ok {
			return errorf("options is not an object")
		}
		if b, ok := m["ignoreCase"].(bool); ok {
			opts.IgnoreCase = b
		}
		return nil
	}
	if len(args) >= 3 {
		s, ok := args[1].(string)
		if !ok {
			s = "[object Object]"
		}
		base, hasBase = s, true
		if err := readOpts(args[2]); err != nil {
			return nil, err
		}
	} else if len(args) == 2 {
		if s, ok := args[1].(string); ok {
			base, hasBase = s, true
		} else if err := readOpts(args[1]); err != nil {
			return nil, err
		}
	}
	switch v := input.(type) {
	case string:
		return NewFromString(v, base, hasBase, opts)
	case map[string]any:
		if hasBase {
			return nil, errorf("init with baseURL")
		}
		return NewFromInit(toInit(v), opts)
	}
	return nil, errorf("bad input")
}

func makeInput(v any) Input {
	switch x := v.(type) {
	case string:
		return Input{Str: x}
	case map[string]any:
		return Input{IsInit: true, Init: toInit(x)}
	}
	return Input{IsInit: true, Init: Init{}}
}

func runMatch(p *Pattern, inputs []any) (*Result, error) {
	in := Input{IsInit: true, Init: Init{}}
	if len(inputs) > 0 {
		in = makeInput(inputs[0])
	}
	base, hasBase := "", false
	if len(inputs) > 1 {
		base, hasBase = fmt.Sprint(inputs[1]), true
	}
	return p.Match(in, base, hasBase)
}

var earlier = map[string][]string{
	"protocol": {},
	"hostname": {"protocol"},
	"port":     {"protocol", "hostname"},
	"username": {},
	"password": {},
	"pathname": {"protocol", "hostname", "port"},
	"search":   {"protocol", "hostname", "port", "pathname"},
	"hash":     {"protocol", "hostname", "port", "pathname", "search"},
}

func urlGetter(u *whatwgurl.URL, comp string) string {
	switch comp {
	case "protocol":
		return u.Scheme
	case "username":
		return u.Username
	case "password":
		return u.Password
	case "hostname":
		return u.Hostname()
	case "port":
		return u.PortString()
	case "pathname":
		return u.PathString()
	case "search":
		return strings.TrimPrefix(u.Search(), "?")
	case "hash":
		return strings.TrimPrefix(u.Hash(), "#")
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func checkEntry(e *wptEntry) error {
	p, err := construct(e.Pattern)
	if e.ExpectedObj == "error" {
		if err == nil {
			return fmt.Errorf("constructor did not throw")
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("constructor threw: %v", err)
	}
	expObj, _ := e.ExpectedObj.(map[string]any)
	var p0 map[string]any
	if len(e.Pattern) > 0 {
		p0, _ = e.Pattern[0].(map[string]any)
	}
	var baseURL *whatwgurl.URL
	if b, ok := p0["baseURL"].(string); ok && b != "" {
		baseURL, _ = whatwgurl.Parse(b, nil)
	} else if len(e.Pattern) > 1 {
		if b, ok := e.Pattern[1].(string); ok {
			baseURL, _ = whatwgurl.Parse(b, nil)
		}
	}
	for i, comp := range componentNames {
		var expected string
		if v, ok := expObj[comp]; ok && v != nil {
			expected = fmt.Sprint(v)
		} else if contains(e.ExactlyEmpty, comp) {
			expected = ""
		} else if s, ok := p0[comp].(string); p0 != nil && ok && s != "" {
			expected = s
		} else if p0 != nil && func() bool {
			for _, c := range earlier[comp] {
				if _, ok := p0[c]; ok {
					return true
				}
			}
			return false
		}() {
			expected = "*"
		} else if baseURL != nil && comp != "username" && comp != "password" {
			expected = urlGetter(baseURL, comp)
		} else {
			expected = "*"
		}
		if got := p.PatternString(i); got != expected {
			return fmt.Errorf("pattern %s = %q, want %q", comp, got, expected)
		}
	}
	res, err := runMatch(p, e.Inputs)
	if e.ExpectedMatch == "error" {
		if err == nil {
			return fmt.Errorf("match did not throw")
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("match threw: %v", err)
	}
	em, ok := e.ExpectedMatch.(map[string]any)
	if !ok {
		if res != nil {
			return fmt.Errorf("matched, want no match")
		}
		return nil
	}
	if res == nil {
		return fmt.Errorf("no match, want match")
	}
	expInputs, ok := em["inputs"].([]any)
	if !ok {
		expInputs = e.Inputs
	}
	if len(res.Inputs) != len(expInputs) {
		return fmt.Errorf("inputs length %d, want %d", len(res.Inputs), len(expInputs))
	}
	for i, in := range res.Inputs {
		if !in.IsInit {
			if s, _ := expInputs[i].(string); s != in.Str {
				return fmt.Errorf("inputs[%d] = %q, want %v", i, in.Str, expInputs[i])
			}
			continue
		}
		ei, _ := expInputs[i].(map[string]any)
		for _, comp := range componentNames {
			got, gok := in.Init[comp]
			want, wok := ei[comp].(string)
			if gok != wok || got != want {
				return fmt.Errorf("inputs[%d].%s = %q, want %v", i, comp, got, ei[comp])
			}
		}
	}
	for i, comp := range componentNames {
		eo, ok := em[comp].(map[string]any)
		if !ok {
			eo = map[string]any{"input": "", "groups": map[string]any{}}
			if !contains(e.ExactlyEmpty, comp) {
				eo["groups"] = map[string]any{"0": ""}
			}
		}
		cr := res.Components[i]
		if cr.Input != eo["input"] {
			return fmt.Errorf("%s.input = %q, want %v", comp, cr.Input, eo["input"])
		}
		got := map[string]any{}
		for _, g := range cr.Groups {
			if g.Matched {
				got[g.Name] = g.Value
			} else {
				got[g.Name] = nil
			}
		}
		want, _ := eo["groups"].(map[string]any)
		if want == nil {
			want = map[string]any{}
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("%s.groups = %v, want %v", comp, got, want)
		}
	}
	return nil
}

func TestWPTData(t *testing.T) {
	dir := wptDir(t)
	var entries []*wptEntry
	loadJSON(t, filepath.Join(dir, "urlpatterntestdata.json"), &entries)
	fails := 0
	for _, e := range entries {
		if err := checkEntry(e); err != nil {
			fails++
			pj, _ := json.Marshal(e.Pattern)
			ij, _ := json.Marshal(e.Inputs)
			t.Errorf("Pattern: %s Inputs: %s: %v", pj, ij, err)
		}
	}
	t.Logf("%d/%d passed", len(entries)-fails, len(entries))
}

func TestWPTCompare(t *testing.T) {
	dir := wptDir(t)
	var entries []struct {
		Component   string `json:"component"`
		Left, Right any
		Expected    int `json:"expected"`
	}
	loadJSON(t, filepath.Join(dir, "urlpattern-compare-test-data.json"), &entries)
	for _, e := range entries {
		l, err1 := construct([]any{e.Left})
		r, err2 := construct([]any{e.Right})
		if err1 != nil || err2 != nil {
			t.Errorf("%v %v: construct: %v %v", e.Left, e.Right, err1, err2)
			continue
		}
		ci := ComponentIndex(e.Component)
		if got := CompareComponent(ci, l, r); got != e.Expected {
			t.Errorf("%s %v %v = %d, want %d", e.Component, e.Left, e.Right, got, e.Expected)
		}
		if got := CompareComponent(ci, r, l); got != -e.Expected {
			t.Errorf("reverse %s %v %v = %d, want %d", e.Component, e.Left, e.Right, got, -e.Expected)
		}
		if CompareComponent(ci, l, l) != 0 || CompareComponent(ci, r, r) != 0 {
			t.Errorf("%s %v %v: self comparison not 0", e.Component, e.Left, e.Right)
		}
	}
}

func TestWPTGenerate(t *testing.T) {
	dir := wptDir(t)
	var entries []struct {
		Pattern   any               `json:"pattern"`
		Component string            `json:"component"`
		Groups    map[string]string `json:"groups"`
		Expected  *string           `json:"expected"`
	}
	loadJSON(t, filepath.Join(dir, "urlpattern-generate-test-data.json"), &entries)
	for _, e := range entries {
		p, err := construct([]any{e.Pattern})
		if err != nil {
			t.Errorf("%v: construct: %v", e.Pattern, err)
			continue
		}
		ci := ComponentIndex(e.Component)
		var got string
		if ci < 0 {
			err = errorf("bad component")
		} else {
			got, err = p.Generate(ci, func(n string) (string, bool) { v, ok := e.Groups[n]; return v, ok })
		}
		if e.Expected == nil {
			if err == nil {
				t.Errorf("%v %s %v: got %q, want error", e.Pattern, e.Component, e.Groups, got)
			}
			continue
		}
		if err != nil || got != *e.Expected {
			t.Errorf("%v %s %v: got %q, %v; want %q", e.Pattern, e.Component, e.Groups, got, err, *e.Expected)
		}
	}
}
