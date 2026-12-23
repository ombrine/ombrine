package profile

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
)

func suggestURLs(h *History, q string, n int) []string {
	var out []string
	for _, s := range h.Suggest(q, n) {
		out = append(out, s.URL)
	}
	return out
}

func TestSuggestRanking(t *testing.T) {
	h := OpenInMemory().History()
	now := time.Now()
	day := 24 * time.Hour
	add := func(u, title string, n int, age time.Duration) {
		for i := 0; i < n; i++ {
			h.Add(u, title, now.Add(-age-time.Duration(i)*time.Minute))
		}
	}
	add("https://github.com/", "GitHub", 30, day)
	add("https://github.com/golang/go/issues", "Issues · golang/go", 3, 2*day)
	add("https://gitlab.com/x/y", "Project", 1, time.Hour)
	add("https://www.digital.example/git-guide", "A git guide", 2, 3*day)
	add("https://example.org/old", "Legit old page", 50, 400*day)
	add("https://news.example/story", "Something about GitHub", 1, time.Hour)

	got := suggestURLs(h, "git", 10)
	if len(got) < 5 || got[0] != "https://github.com/" {
		t.Fatalf("git: %v", got)
	}
	// host-prefix matches before word-start and title matches
	pos := map[string]int{}
	for i, u := range got {
		pos[u] = i
	}
	if pos["https://gitlab.com/x/y"] > pos["https://www.digital.example/git-guide"] {
		t.Errorf("host prefix should beat a path word: %v", got)
	}
	if _, ok := pos["https://example.org/old"]; ok && pos["https://example.org/old"] < pos["https://gitlab.com/x/y"] {
		t.Errorf("mid-word title match ranked too high: %v", got)
	}
	// inline: the input is a prefix of the URL
	s := h.Suggest("github.com/go", 3)
	if len(s) == 0 || s[0].URL != "https://github.com/golang/go/issues" || !s[0].Inline {
		t.Errorf("inline: %+v", s)
	}
	if s := h.Suggest("www.digital", 1); len(s) != 1 || !s[0].Inline {
		t.Errorf("www prefix: %+v", s)
	}
	if s := h.Suggest("https://gith", 1); len(s) != 1 || s[0].URL != "https://github.com/" || !s[0].Inline {
		t.Errorf("scheme prefix: %+v", s)
	}
	// every term must match
	if got := suggestURLs(h, "golang issues", 5); len(got) != 1 {
		t.Errorf("multi-term: %v", got)
	}
	if got := suggestURLs(h, "golang nomatch", 5); len(got) != 0 {
		t.Errorf("multi-term miss: %v", got)
	}
	// mid-word substrings do not start a match
	if got := suggestURLs(h, "ithub", 5); len(got) != 0 {
		t.Errorf("mid-word: %v", got)
	}
	// recency: same count, newer wins
	add("https://alpha.example/a", "Recent", 3, time.Hour)
	add("https://alpha.example/b", "Ancient", 3, 200*day)
	if got := suggestURLs(h, "alpha", 2); len(got) != 2 || got[0] != "https://alpha.example/a" {
		t.Errorf("recency: %v", got)
	}
	// typed URLs rank higher
	add("https://beta.example/one", "One", 2, day)
	add("https://beta.example/two", "Two", 2, day)
	h.MarkTyped("https://beta.example/two")
	if got := suggestURLs(h, "beta", 2); got[0] != "https://beta.example/two" {
		t.Errorf("typed: %v", got)
	}
	// a typed mark before the visit is applied when the visit arrives
	h.MarkTyped("https://gamma.example/")
	h.Add("https://gamma.example/", "G", time.Time{})
	if _, typed, _ := h.URLInfo("https://gamma.example/"); typed != 1 {
		t.Errorf("pending typed: %d", typed)
	}
}

func TestSuggestMaintenance(t *testing.T) {
	h := OpenInMemory().History()
	h.Add("https://keep.example/", "Keep", time.Time{})
	h.Add("https://drop.example/", "Drop", time.Time{})
	h.Add("https://title.example/", "", time.Time{})
	h.SetTitle("https://title.example/", "Zebra crossing")
	if got := suggestURLs(h, "zebra", 5); len(got) != 1 {
		t.Errorf("title words: %v", got)
	}
	h.SetTitle("https://title.example/", "Lion")
	if got := suggestURLs(h, "zebra", 5); len(got) != 0 {
		t.Errorf("old title still matches: %v", got)
	}
	h.Delete("https://drop.example/")
	if got := suggestURLs(h, "drop", 5); len(got) != 0 {
		t.Errorf("deleted: %v", got)
	}
	h.Clear()
	if got := suggestURLs(h, "keep", 5); len(got) != 0 {
		t.Errorf("cleared: %v", got)
	}
	// stale postings trigger a rebuild without losing live entries
	for i := 0; i < 3000; i++ {
		u := fmt.Sprintf("https://churn.example/%d", i)
		h.Add(u, "churn", time.Time{})
		if i%3 != 0 {
			h.Delete(u)
		}
	}
	if got := suggestURLs(h, "churn", 2000); len(got) != 1000 {
		t.Errorf("after churn: %d", len(got))
	}
}

func TestHistoryTypedPersisted(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	h := p.History()
	h.Add("https://t.example/", "T", time.Time{})
	h.MarkTyped("https://t.example/")
	h.MarkTyped("https://t.example/")
	p.Close()
	p = open(t, dir)
	if _, typed, _ := p.History().URLInfo("https://t.example/"); typed != 2 {
		t.Errorf("typed after reload: %d", typed)
	}
	p.History().compactLocked()
	p.Close()
	p = open(t, dir)
	defer p.Close()
	if v, typed, _ := p.History().URLInfo("https://t.example/"); typed != 2 || v != 1 {
		t.Errorf("typed after compaction: %d %d", v, typed)
	}
}

func TestHistoryDeleteRanges(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	h := p.History()
	d0 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.Local)
	h.Add("https://a.example/x", "x", d0)
	h.Add("https://a.example/x", "x", d0.Add(24*time.Hour))
	h.Add("https://sub.a.example/y", "y", d0)
	h.Add("https://notaexample/z", "z", d0)
	h.Add("https://b.example/", "b", d0.Add(24*time.Hour))
	// one URL's visits on one day
	if !h.DeleteVisits("https://a.example/x", d0.Add(-time.Hour), d0.Add(time.Hour)) {
		t.Fatal("DeleteVisits")
	}
	if v, _, _ := h.URLInfo("https://a.example/x"); v != 1 {
		t.Errorf("visits left %d", v)
	}
	// rows per day
	if rows := h.Query("", time.Time{}, 0); len(rows) != 4 {
		t.Errorf("rows %+v", rows)
	}
	if rows := h.Query("EXAMPLE/z", time.Time{}, 0); len(rows) != 1 {
		t.Errorf("query %+v", rows)
	}
	if rows := h.Query("", d0.Add(time.Hour), 0); len(rows) != 2 {
		t.Errorf("before: %+v", rows)
	}
	// the whole site, subdomains included, not look-alikes
	if n := h.DeleteHost("A.example"); n != 2 {
		t.Errorf("DeleteHost removed %d", n)
	}
	// a whole day
	h.DeleteVisits("", d0.Add(-10*time.Hour), d0.Add(14*time.Hour))
	p.Close()
	p = open(t, dir)
	defer p.Close()
	vs := p.History().Visits()
	if len(vs) != 1 || vs[0].URL != "https://b.example/" {
		t.Errorf("after reopen: %+v", vs)
	}
}

// benchHistory builds a history with n distinct URLs.
func benchHistory(n int) *History {
	h := OpenInMemory().History()
	rng := rand.New(rand.NewSource(1))
	words := strings.Fields("news shop wiki docs blog forum video music photo maps mail search code issues pull release login account cart product review travel hotel flight weather sport game recipe")
	hosts := make([]string, 3000)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("%s%d.%s", words[rng.Intn(len(words))], i, []string{"com", "org", "net", "fr", "de"}[rng.Intn(5)])
	}
	now := time.Now()
	for i := 0; i < n; i++ {
		u := fmt.Sprintf("https://%s/%s/%s-%d?id=%d", hosts[rng.Intn(len(hosts))], words[rng.Intn(len(words))], words[rng.Intn(len(words))], i, rng.Int())
		title := fmt.Sprintf("%s %s %s page %d", strings.ToUpper(words[rng.Intn(len(words))][:1])+words[rng.Intn(len(words))], words[rng.Intn(len(words))], words[rng.Intn(len(words))], i)
		h.Add(u, title, now.Add(-time.Duration(rng.Intn(365*24))*time.Hour))
	}
	return h
}

func TestSuggestSpeed100k(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	h := benchHistory(MaxHistoryVisits)
	h.Suggest("warmup", 8)
	for _, q := range []string{"s", "sh", "shop", "news12", "wiki docs", "product review", "zzz", "https://maps1"} {
		best := time.Hour
		for i := 0; i < 5; i++ {
			start := time.Now()
			h.Suggest(q, 8)
			best = min(best, time.Since(start))
		}
		t.Logf("%-16q %v", q, best)
		// generous bound for slow/loaded test machines; typical is well
		// under 10 ms even for one-letter input
		if best > 60*time.Millisecond {
			t.Errorf("Suggest(%q) took %v", q, best)
		}
	}
}

func BenchmarkSuggest100k(b *testing.B) {
	h := benchHistory(MaxHistoryVisits)
	for _, q := range []string{"s", "shop", "wiki docs", "news12"} {
		b.Run(q, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				h.Suggest(q, 8)
			}
		})
	}
}

// A typed address that redirected (wikipedia.org -> www.wikipedia.org)
// counts as typed for the destination, which can then be completed
// inline from the host without "www." (Chromium's redirect chains).
func TestHistoryTypedRedirect(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	h := p.History()
	h.MarkTyped("https://wikipedia.org/")
	h.AddRedirected("https://wikipedia.org/", "https://www.wikipedia.org/", "Wikipedia", time.Time{})
	if _, typed, _ := h.URLInfo("https://www.wikipedia.org/"); typed != 1 {
		t.Fatalf("destination typed count: %d", typed)
	}
	if v, _, _ := h.URLInfo("https://wikipedia.org/"); v != 0 {
		t.Errorf("redirect source got %d visits", v)
	}
	s := h.Suggest("wik", 3)
	if len(s) == 0 || s[0].URL != "https://www.wikipedia.org/" || !s[0].Inline || s[0].Typed != 1 {
		t.Errorf("suggest: %+v", s)
	}
	// the mark is used once: a later untyped redirect from the same URL
	// adds no typed credit
	h.AddRedirected("https://wikipedia.org/", "https://www.wikipedia.org/", "", time.Time{})
	if _, typed, _ := h.URLInfo("https://www.wikipedia.org/"); typed != 1 {
		t.Errorf("typed count after an untyped redirect: %d", typed)
	}
	// persisted in the journal
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = Open(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, typed, _ := p.History().URLInfo("https://www.wikipedia.org/"); typed != 1 {
		t.Errorf("typed count after reopening: %d", typed)
	}
}

func TestHistoryTopSites(t *testing.T) {
	h := OpenInMemory().History()
	now := time.Now()
	add := func(u, title string, n int) {
		for i := 0; i < n; i++ {
			h.Add(u, title, now.Add(-time.Duration(i)*time.Hour))
		}
	}
	add("https://www.wikipedia.org/", "Wikipedia", 2)
	add("https://wikipedia.org/wiki/A", "A", 3) // same site without www
	add("https://news.example/story/1", "Story", 4)
	add("https://news.example/story/2", "Story 2", 1)
	add("https://rare.example/", "Rare", 1)
	add("file:///tmp/x.html", "Local", 9)
	got := h.TopSites(2)
	if len(got) != 2 || got[0].URL != "https://news.example/story/1" || got[1].URL != "https://www.wikipedia.org/" || got[1].Title != "Wikipedia" {
		t.Fatalf("top sites: %+v", got)
	}
	if all := h.TopSites(10); len(all) != 3 || all[2].URL != "https://rare.example/" {
		t.Fatalf("all top sites: %+v", all)
	}
}
