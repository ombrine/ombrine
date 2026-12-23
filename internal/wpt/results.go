//go:build linux

package wpt

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Summary counts results for one directory.
type Summary struct {
	Dir      string `json:"dir"`
	Tests    int    `json:"tests"`
	Skipped  int    `json:"skipped"`
	OK       int    `json:"ok"`       // harness OK / reftest+crashtest PASS
	Error    int    `json:"error"`    // harness ERROR / reftest FAIL+ERROR
	Timeout  int    `json:"timeout"`  // test-level timeouts
	Crash    int    `json:"crash"`    // engine panics
	SubTotal int    `json:"subtests"` // testharness subtests
	SubPass  int    `json:"sub_pass"`
	SubFail  int    `json:"sub_fail"`
	SubTime  int    `json:"sub_timeout"`
	SubNot   int    `json:"sub_notrun"`
	RefTotal int    `json:"reftests"`
	RefPass  int    `json:"ref_pass"`
}

// PassRate is the share of passing units: subtests for testharness tests,
// whole tests for reftests and crashtests. A testharness test that
// reported no subtests counts as one unit (pass iff harness OK).
func (s *Summary) PassRate() float64 {
	total := s.SubTotal + s.RefTotal
	if total == 0 {
		return 0
	}
	return float64(s.SubPass+s.RefPass) / float64(total)
}

func (s *Summary) add(r *Result) {
	s.Tests++
	switch r.Status {
	case "SKIP":
		s.Skipped++
		return
	case "OK", "PASS":
		s.OK++
	case "TIMEOUT":
		s.Timeout++
	case "CRASH":
		s.Crash++
	default:
		s.Error++
	}
	if r.Kind != KindTestharness {
		s.RefTotal++
		if r.Status == "PASS" {
			s.RefPass++
		}
		return
	}
	if len(r.Subtests) == 0 {
		// A harness-level result only (single-page test or no results).
		s.SubTotal++
		if r.Status == "OK" {
			s.SubPass++
		} else if r.Status == "TIMEOUT" {
			s.SubTime++
		} else {
			s.SubFail++
		}
		return
	}
	for _, st := range r.Subtests {
		s.SubTotal++
		switch st.Status {
		case "PASS":
			s.SubPass++
		case "TIMEOUT":
			s.SubTime++
		case "NOTRUN":
			s.SubNot++
		default:
			s.SubFail++
		}
	}
}

// Summarize groups results by directory prefix of at most depth
// components (0: full directory). The "" entry is the total.
func Summarize(results []*Result, depth int) []*Summary {
	m := map[string]*Summary{}
	get := func(d string) *Summary {
		if m[d] == nil {
			m[d] = &Summary{Dir: d}
		}
		return m[d]
	}
	for _, r := range results {
		d := resultDir(r.ID)
		if depth > 0 {
			parts := strings.Split(d, "/")
			if len(parts) > depth {
				parts = parts[:depth]
			}
			d = strings.Join(parts, "/")
		}
		get(d).add(r)
		get("").add(r)
	}
	out := make([]*Summary, 0, len(m))
	for _, s := range m {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dir < out[j].Dir })
	return out
}

func resultDir(id string) string {
	p := id
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	return strings.TrimPrefix(path.Dir(p), "/")
}

// FormatSummary renders summaries as a text table.
func FormatSummary(sums []*Summary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-44s %6s %5s %5s %5s %5s %5s | %7s %7s %6s %6s | %6s %6s | %6s\n",
		"dir", "tests", "skip", "ok", "err", "tmout", "crash", "subtest", "pass", "fail", "tmo+nr", "reftst", "pass", "rate")
	for _, s := range sums {
		d := s.Dir
		if d == "" {
			d = "TOTAL"
		}
		fmt.Fprintf(&b, "%-44s %6d %5d %5d %5d %5d %5d | %7d %7d %6d %6d | %6d %6d | %5.1f%%\n",
			clip(d, 44), s.Tests, s.Skipped, s.OK, s.Error, s.Timeout, s.Crash,
			s.SubTotal, s.SubPass, s.SubFail, s.SubTime+s.SubNot, s.RefTotal, s.RefPass, 100*s.PassRate())
	}
	return b.String()
}

// Expected is the expectation for one test: its status when not OK/PASS
// and the names of subtests expected not to pass. Flaky tests are
// recorded but never reported.
//
// When most subtests fail the entry is inverted to stay small: FailOthers
// is set and Pass lists the subtests expected to pass; every other
// subtest is expected not to pass.
type Expected struct {
	Status     string   `json:"status,omitempty"`
	Fail       []string `json:"fail,omitempty"`
	FailOthers bool     `json:"fail_others,omitempty"`
	Pass       []string `json:"pass,omitempty"`
	Flaky      bool     `json:"flaky,omitempty"`
}

// expectFail reports whether subtest name is expected not to pass.
func (e *Expected) expectFail() func(name string) bool {
	if e == nil {
		return func(string) bool { return false }
	}
	set := map[string]bool{}
	list := e.Fail
	if e.FailOthers {
		list = e.Pass
	}
	for _, n := range list {
		set[n] = true
	}
	if e.FailOthers {
		return func(n string) bool { return !set[n] }
	}
	return func(n string) bool { return set[n] }
}

// ExpectationFile is testdata/wpt/expectations/<group>.json. Tests not
// listed are expected to pass completely.
type ExpectationFile struct {
	Comment string               `json:"comment,omitempty"`
	Commit  string               `json:"wpt_commit,omitempty"`
	Tests   map[string]*Expected `json:"tests"`
}

// Group returns the expectations group of a test ID: the first path
// component, or the first two for css/ and html/ (large trees).
func Group(id string) string {
	p := strings.TrimPrefix(id, "/")
	parts := strings.Split(p, "/")
	if len(parts) >= 3 && (parts[0] == "css" || parts[0] == "html") {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

// LoadExpectations reads the file of a group (nil, nil if absent).
func LoadExpectations(dir, group string) (*ExpectationFile, error) {
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(group)+".json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f ExpectationFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("wpt: %s: %v", group, err)
	}
	if f.Tests == nil {
		f.Tests = map[string]*Expected{}
	}
	return &f, nil
}

// expectedFor derives the expectation entry from a result (nil = all pass).
func expectedFor(r *Result) *Expected {
	if r.Status == "SKIP" {
		return nil
	}
	e := &Expected{}
	if r.Status != "OK" && r.Status != "PASS" {
		e.Status = r.Status
	}
	// A name used by several subtests is expected to fail if any fails.
	failed := map[string]bool{}
	var names []string
	for _, st := range r.Subtests {
		if _, ok := failed[st.Name]; !ok {
			names = append(names, st.Name)
		}
		failed[st.Name] = failed[st.Name] || st.Status != "PASS"
	}
	var pass []string
	for _, n := range names {
		if failed[n] {
			e.Fail = append(e.Fail, n)
		} else {
			pass = append(pass, n)
		}
	}
	if e.Status == "" && len(e.Fail) == 0 {
		return nil
	}
	if len(e.Fail) > 8 && len(pass) < len(e.Fail) {
		e.Fail, e.Pass, e.FailOthers = nil, pass, true
	}
	sort.Strings(e.Fail)
	sort.Strings(e.Pass)
	return e
}

// Comparison is the outcome of checking results against expectations.
type Comparison struct {
	Regressions []string // human-readable lines
	Fixed       []string
	NoBaseline  []string // groups without an expectations file
}

// Compare checks results against the expectations in dir.
func Compare(dir string, results []*Result) (*Comparison, error) {
	c := &Comparison{}
	files := map[string]*ExpectationFile{}
	missing := map[string]bool{}
	for _, r := range results {
		if r.Status == "SKIP" {
			continue
		}
		g := Group(r.ID)
		f, ok := files[g]
		if !ok && !missing[g] {
			var err error
			f, err = LoadExpectations(dir, g)
			if err != nil {
				return nil, err
			}
			if f == nil {
				missing[g] = true
				c.NoBaseline = append(c.NoBaseline, g)
			}
			files[g] = f
		}
		if f == nil {
			continue
		}
		exp := f.Tests[r.ID]
		if exp != nil && exp.Flaky {
			continue
		}
		expStatus := "OK"
		if r.Kind != KindTestharness {
			expStatus = "PASS"
		}
		if exp != nil && exp.Status != "" {
			expStatus = exp.Status
		}
		expFail := exp.expectFail()
		good := func(s string) bool { return s == "OK" || s == "PASS" }
		switch {
		case good(expStatus) && !good(r.Status):
			c.Regressions = append(c.Regressions, fmt.Sprintf("%s: status %s (expected %s) %s", r.ID, r.Status, expStatus, clip(r.Message, 200)))
		case !good(expStatus) && good(r.Status):
			c.Fixed = append(c.Fixed, fmt.Sprintf("%s: status %s (expected %s)", r.ID, r.Status, expStatus))
		}
		for _, st := range r.Subtests {
			switch {
			case st.Status != "PASS" && !expFail(st.Name):
				c.Regressions = append(c.Regressions, fmt.Sprintf("%s: subtest %q %s (expected PASS) %s", r.ID, clip(st.Name, 200), st.Status, clip(st.Message, 200)))
			case st.Status == "PASS" && expFail(st.Name):
				c.Fixed = append(c.Fixed, fmt.Sprintf("%s: subtest %q now passes", r.ID, clip(st.Name, 200)))
			}
		}
	}
	sort.Strings(c.NoBaseline)
	return c, nil
}

// UpdateExpectations rewrites the expectation entries of every test in
// results (other tests in the files are kept). Flaky marks are kept.
func UpdateExpectations(dir, commit string, results []*Result) ([]string, error) {
	byGroup := map[string][]*Result{}
	for _, r := range results {
		byGroup[Group(r.ID)] = append(byGroup[Group(r.ID)], r)
	}
	var written []string
	groups := make([]string, 0, len(byGroup))
	for g := range byGroup {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	for _, g := range groups {
		f, err := LoadExpectations(dir, g)
		if err != nil {
			return written, err
		}
		if f == nil {
			f = &ExpectationFile{Tests: map[string]*Expected{}}
		}
		f.Comment = "WPT expectations for " + g + "/ (cmd/wpt -update). Tests not listed are expected to pass; status is the expected harness status when not OK/PASS; fail lists subtests expected not to pass; with fail_others, every subtest not in pass is expected not to pass."
		if commit != "" {
			f.Commit = commit
		}
		for _, r := range byGroup[g] {
			if r.Status == "SKIP" {
				delete(f.Tests, r.ID)
				continue
			}
			old := f.Tests[r.ID]
			e := expectedFor(r)
			if old != nil && old.Flaky {
				if e == nil {
					e = &Expected{}
				}
				e.Flaky = true
			}
			if e == nil {
				delete(f.Tests, r.ID)
			} else {
				f.Tests[r.ID] = e
			}
		}
		fp := filepath.Join(dir, filepath.FromSlash(g)+".json")
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			return written, err
		}
		b, err := marshalSorted(f)
		if err != nil {
			return written, err
		}
		if err := os.WriteFile(fp, b, 0o644); err != nil {
			return written, err
		}
		written = append(written, fp)
	}
	return written, nil
}

// marshalSorted writes the file with one test per line block, keys sorted
// (encoding/json sorts map keys).
func marshalSorted(f *ExpectationFile) ([]byte, error) {
	b, err := json.MarshalIndent(f, "", " ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ResultLog appends results to a JSON-lines file (crash-safe progress;
// -resume reads it back).
type ResultLog struct {
	f *os.File
	w *bufio.Writer
}

// OpenResultLog opens path for appending.
func OpenResultLog(path string) (*ResultLog, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &ResultLog{f: f, w: bufio.NewWriter(f)}, nil
}

// Start records that a test started (a start without a result marks a
// test that crashed the process).
func (l *ResultLog) Start(id string) {
	b, _ := json.Marshal(map[string]string{"start": id})
	l.w.Write(append(b, '\n'))
	l.w.Flush()
}

// Add appends a result.
func (l *ResultLog) Add(r *Result) {
	b, _ := json.Marshal(r)
	l.w.Write(append(b, '\n'))
	l.w.Flush()
}

// Close closes the log.
func (l *ResultLog) Close() error {
	l.w.Flush()
	return l.f.Close()
}

// ReadResultLog reads a JSON-lines log: results by ID (last wins) and the
// number of times each test was started.
func ReadResultLog(path string) (map[string]*Result, map[string]int, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]*Result{}, map[string]int{}, nil
		}
		return nil, nil, err
	}
	defer f.Close()
	res := map[string]*Result{}
	starts := map[string]int{}
	br := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var probe struct {
				Start string `json:"start"`
				ID    string `json:"id"`
			}
			if json.Unmarshal(line, &probe) == nil {
				if probe.Start != "" {
					starts[probe.Start]++
				} else if probe.ID != "" {
					var r Result
					if json.Unmarshal(line, &r) == nil {
						res[r.ID] = &r
					}
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return res, starts, err
		}
	}
	return res, starts, nil
}
