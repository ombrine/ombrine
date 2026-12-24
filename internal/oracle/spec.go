//go:build linux

package oracle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// DefaultHeight is the viewport height of every case (CSS px).
const DefaultHeight = 800

// Spec is the JSON sidecar of a case (<name>.json next to <name>.html).
// Field order here is the order -update-known writes them back in.
type Spec struct {
	// Title says what the case checks, in a sentence.
	Title string `json:"title,omitempty"`
	// Source records provenance (e.g. "top-site reduction: grid
	// reduction, rewritten"). Optional.
	Source string `json:"source,omitempty"`
	// Kind is "" (a static case: load, settle, probe) or "interact": after
	// load and settling, Steps are performed with real input events (CDP
	// Input.*, WebDriver actions, our Page.SendInput), then the probes run.
	Kind string `json:"kind,omitempty"`
	// Width is the viewport width (default 800); the height is always 800.
	Width int `json:"width,omitempty"`
	// Round is the rect rounding step for layout probes: 1 (default) or
	// 0.01.
	Round float64 `json:"round,omitempty"`
	// Tolerance (px) lets layout/paint rect coordinates differ by up to
	// this much. Only for cases whose subject is not vertical font
	// metrics (Blink rounds ascent/descent to whole pixels; see
	// inline/strut-line-box for that difference itself).
	Tolerance float64 `json:"tolerance,omitempty"`
	// Wait is an optional JS condition polled (after load and settling)
	// until it is truthy, on both engines, before probing.
	Wait string `json:"wait,omitempty"`
	// ShotNow takes the screenshot of paint/pixels probes as soon as the
	// wait condition holds, without our engine first waiting for idle (no
	// fetch in flight): cases about timing, such as font-display periods
	// with a font still loading (Chromium's screenshot never waits).
	ShotNow bool `json:"shot_now,omitempty"`
	// AllowErrors lets the fixture throw (cases about error handling).
	AllowErrors bool `json:"allow_errors,omitempty"`
	// Cacheable serves the case page with Cache-Control: no-cache
	// instead of no-store (every engine revalidates it but may keep it in
	// its back/forward cache: cases about bfcache restoration).
	Cacheable bool `json:"cacheable,omitempty"`
	// Headers are extra response headers of the case page (e.g.
	// Content-Security-Policy, for header-only directives). With a
	// Content-Security-Policy header the injected monitor script carries
	// nonce="oracle-monitor" (MonitorNonce): list 'nonce-oracle-monitor'
	// in script-src. Static resources take theirs from a "<file>.headers"
	// sidecar ("Name: value" lines).
	Headers map[string]string `json:"headers,omitempty"`
	// ColorScheme is the emulated prefers-color-scheme: "" or "light"
	// (default) or "dark" (dark UA defaults of pages that opt in).
	ColorScheme string `json:"color_scheme,omitempty"`
	// Scrollbars shows classic scrollbars (Chromium's 15px Fluent
	// scrollbars, our layout's classic ones) instead of hiding them.
	Scrollbars bool `json:"scrollbars,omitempty"`
	// Threshold overrides the pixel thresholds for pixels probes.
	Threshold *PixelThreshold `json:"threshold,omitempty"`
	// Steps are the input steps of an interact case (see Step).
	Steps []Step `json:"steps,omitempty"`
	// Probes are run in order (Go-side layout/link/hit/paint first on both
	// engines, then css/js, so side effects line up).
	Probes []Probe `json:"probes"`
	// KnownFailure marks a documented engine bug (the reason, with the
	// owning package). Failing → XFAIL; passing → XPASS (fails the run).
	KnownFailure string `json:"known_failure,omitempty"`
	// SecondOpinion records what Firefox and WebKit answer where Chromium
	// and our engine disagree (from -second-opinion runs): whether they
	// side with Chromium (our bug) or with us (a Chromium quirk or an
	// underspecified area).
	SecondOpinion string `json:"second_opinion,omitempty"`
}

// Probe is one question asked of both engines. Exactly one of the kind
// fields is set.
type Probe struct {
	// Layout: CSS selector → border box [x, y, w, h] in document
	// coordinates (null if the element has no box). With All, the rects of
	// every match.
	Layout string `json:"layout,omitempty"`
	All    bool   `json:"all,omitempty"`
	// Marker (layout probes only) is the element's unique opaque
	// background colour "#rrggbb". When set, each engine's painted pixels
	// of that colour must also cover its own reported rect (±1px per edge,
	// clipped to the viewport): the marker-colour cross-check that
	// validates painting against layout.
	Marker string `json:"marker,omitempty"`
	// CSS: selector + property → normalized computed value.
	CSS    string `json:"css,omitempty"`
	Prop   string `json:"prop,omitempty"`
	Pseudo string `json:"pseudo,omitempty"` // e.g. "::before"
	// Link: point → href attribute of the link (a/area with href) under
	// it, or null.
	Link []float64 `json:"link,omitempty"`
	// Hit: point → the element under it, described as tag#id.class.
	Hit []float64 `json:"hit,omitempty"`
	// JS: expression evaluated in the page (global scope) → JSON.
	JS string `json:"js,omitempty"`
	// Paint: an opaque marker colour "#rrggbb" → bounding box [x,y,w,h] of
	// the viewport pixels painted exactly that colour (null if none). This
	// validates painting, not just layout geometry.
	Paint string `json:"paint,omitempty"`
	// Pixels: screenshot comparison of the viewport (or Clip [x,y,w,h]).
	Pixels bool      `json:"pixels,omitempty"`
	Clip   []float64 `json:"clip,omitempty"`
	// Note is a free-form comment.
	Note string `json:"note,omitempty"`
}

// PixelThreshold are the screenshot tolerances (defaults: mean
// channel difference ≤ 1.5/255, fewer than 1% of pixels with a channel
// differing by more than 96/255).
type PixelThreshold struct {
	MeanDiff float64 `json:"mean"`      // in 0..255 channel units
	BadDelta int     `json:"bad_delta"` // channel delta that makes a pixel "bad"
	BadFrac  float64 `json:"bad_frac"`  // maximum fraction of bad pixels (exclusive)
}

// DefaultThreshold is the default tolerance.
var DefaultThreshold = PixelThreshold{MeanDiff: 1.5, BadDelta: 96, BadFrac: 0.01}

// Kind returns the probe kind name.
func (p *Probe) Kind() string {
	switch {
	case p.Layout != "":
		return "layout"
	case p.CSS != "":
		return "css"
	case p.Link != nil:
		return "link"
	case p.Hit != nil:
		return "hit"
	case p.JS != "":
		return "js"
	case p.Paint != "":
		return "paint"
	case p.Pixels:
		return "pixels"
	}
	return ""
}

// Desc is a short human-readable description of the probe.
func (p *Probe) Desc() string {
	switch p.Kind() {
	case "layout":
		if p.All {
			return "layout all " + p.Layout
		}
		return "layout " + p.Layout
	case "css":
		return "css " + p.CSS + p.Pseudo + " " + p.Prop
	case "link":
		return fmt.Sprintf("link at (%g,%g)", p.Link[0], p.Link[1])
	case "hit":
		return fmt.Sprintf("hit at (%g,%g)", p.Hit[0], p.Hit[1])
	case "js":
		s := p.JS
		if len(s) > 80 {
			s = s[:77] + "..."
		}
		return "js " + s
	case "paint":
		return "paint " + p.Paint
	case "pixels":
		if p.Clip != nil {
			return fmt.Sprintf("pixels clip %v", p.Clip)
		}
		return "pixels"
	}
	return "?"
}

// goSide reports whether our engine answers the probe from Go (layout
// tree / screenshot) rather than page JavaScript.
func (p *Probe) goSide() bool {
	switch p.Kind() {
	case "layout", "link", "hit", "paint", "pixels":
		return true
	}
	return false
}

// Case is a loaded case.
type Case struct {
	Name     string // unique: "<category>/<file stem>"
	Category string
	HTMLPath string
	SpecPath string
	HTML     []byte
	Spec     Spec
}

// Width returns the viewport width.
func (c *Case) Width() int {
	if c.Spec.Width > 0 {
		return c.Spec.Width
	}
	return 800
}

func (c *Case) round() float64 {
	if c.Spec.Round > 0 {
		return c.Spec.Round
	}
	return 1
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var hexColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Validate checks a spec for structural mistakes.
func (s *Spec) Validate() error {
	if len(s.Probes) == 0 {
		return errors.New("no probes")
	}
	switch s.Kind {
	case "":
		if len(s.Steps) > 0 {
			return errors.New(`steps need "kind": "interact"`)
		}
	case "interact":
		if len(s.Steps) == 0 || len(s.Steps) > 100 {
			return errors.New("interact cases need 1..100 steps")
		}
		for i := range s.Steps {
			if err := s.Steps[i].validate(); err != nil {
				return fmt.Errorf("step %d: %v", i, err)
			}
		}
	default:
		return fmt.Errorf("unknown kind %q", s.Kind)
	}
	for k, v := range s.Headers {
		if !headerNameRe.MatchString(k) || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("bad header %q", k)
		}
	}
	if s.Width != 0 && (s.Width < 100 || s.Width > 4000) {
		return fmt.Errorf("width %d out of range", s.Width)
	}
	if s.Tolerance < 0 || s.Tolerance > 2 {
		return fmt.Errorf("tolerance must be within 0..2 px")
	}
	if s.Round != 0 && s.Round != 1 && s.Round != 0.01 {
		return fmt.Errorf("round must be 1 or 0.01")
	}
	for i := range s.Probes {
		p := &s.Probes[i]
		n := 0
		for _, set := range []bool{p.Layout != "", p.CSS != "", p.Link != nil, p.Hit != nil, p.JS != "", p.Paint != "", p.Pixels} {
			if set {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("probe %d: exactly one kind must be set", i)
		}
		switch p.Kind() {
		case "css":
			if p.Prop == "" {
				return fmt.Errorf("probe %d: css needs prop", i)
			}
		case "link":
			if len(p.Link) != 2 {
				return fmt.Errorf("probe %d: link needs [x, y]", i)
			}
		case "hit":
			if len(p.Hit) != 2 {
				return fmt.Errorf("probe %d: hit needs [x, y]", i)
			}
		case "paint":
			if !hexColorRe.MatchString(p.Paint) {
				return fmt.Errorf("probe %d: paint needs #rrggbb", i)
			}
		case "pixels":
			if p.Clip != nil && len(p.Clip) != 4 {
				return fmt.Errorf("probe %d: clip needs [x, y, w, h]", i)
			}
		}
		if p.Marker != "" && (p.Kind() != "layout" || p.All || !hexColorRe.MatchString(p.Marker)) {
			return fmt.Errorf("probe %d: marker needs a single layout probe and #rrggbb", i)
		}
		if p.All && p.Kind() != "layout" {
			return fmt.Errorf("probe %d: all is for layout probes", i)
		}
	}
	return nil
}

// LoadCorpus loads every case under dir (dir/<category>/<name>.html with a
// <name>.json sidecar). Cases are sorted by name.
func LoadCorpus(dir string) ([]*Case, error) {
	cats, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []*Case
	for _, cat := range cats {
		if !cat.IsDir() {
			continue
		}
		if !nameRe.MatchString(cat.Name()) {
			return nil, fmt.Errorf("bad category directory name %q", cat.Name())
		}
		files, err := os.ReadDir(filepath.Join(dir, cat.Name()))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			stem := strings.TrimSuffix(f.Name(), ".json")
			if !nameRe.MatchString(stem) {
				return nil, fmt.Errorf("%s/%s: bad case name", cat.Name(), f.Name())
			}
			c, err := LoadCase(filepath.Join(dir, cat.Name()), stem)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// LoadCase loads <dir>/<stem>.html and .json.
func LoadCase(dir, stem string) (*Case, error) {
	cat := filepath.Base(dir)
	c := &Case{
		Name:     cat + "/" + stem,
		Category: cat,
		HTMLPath: filepath.Join(dir, stem+".html"),
		SpecPath: filepath.Join(dir, stem+".json"),
	}
	b, err := os.ReadFile(c.SpecPath)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c.Spec); err != nil {
		return nil, fmt.Errorf("%s: %w", c.SpecPath, err)
	}
	if err := c.Spec.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", c.SpecPath, err)
	}
	c.HTML, err = os.ReadFile(c.HTMLPath)
	if err != nil {
		return nil, fmt.Errorf("%s: missing html: %w", c.Name, err)
	}
	return c, nil
}

// WriteSpec rewrites the case's JSON sidecar (used by -update-known).
func (c *Case) WriteSpec() error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(&c.Spec); err != nil {
		return err
	}
	return os.WriteFile(c.SpecPath, buf.Bytes(), 0o644)
}
