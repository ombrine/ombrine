package spell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func waitState(t *testing.T, m *Manager, want LangState) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := m.Status(); len(st) == 1 && st[0].State == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state %v never reached: %+v", want, m.Status())
}

// FetchOnDemand: configuring a language without a local dictionary
// downloads nothing; AllowDownloads starts the download (still verified)
// and reports the waiting language once.
func TestManagerFetchOnDemand(t *testing.T) {
	withTestCatalog(t)
	var fetched atomic.Int32
	fetch := func(ctx context.Context, url string, max int64) ([]byte, error) {
		fetched.Add(1)
		switch {
		case strings.HasSuffix(url, "tt/tt_TT.aff"):
			return []byte(testAff), nil
		case strings.HasSuffix(url, "tt/tt_TT.dic"):
			return []byte(testDic), nil
		}
		return nil, errors.New("404")
	}
	dir := t.TempDir()
	m := NewManager(ManagerConfig{Dir: dir, Fetch: fetch, FetchOnDemand: true})
	defer m.Close()
	m.Configure(true, []string{"tt"})
	waitState(t, m, LangWaiting)
	m.Configure(true, []string{"tt"}) // a settings change: still waiting
	waitState(t, m, LangWaiting)
	time.Sleep(50 * time.Millisecond)
	if n := fetched.Load(); n != 0 {
		t.Fatalf("%d downloads before AllowDownloads", n)
	}
	if m.Checker() != nil {
		t.Fatalf("checker without a dictionary")
	}
	w := m.AllowDownloads()
	if len(w) != 1 || w[0].Lang != "tt" || w[0].Name == "" {
		t.Fatalf("AllowDownloads = %+v, want the waiting tt", w)
	}
	waitReady(t, m)
	if n := fetched.Load(); n != 2 {
		t.Errorf("%d downloads, want 2 (aff, dic)", n)
	}
	if w := m.AllowDownloads(); len(w) != 0 {
		t.Errorf("second AllowDownloads = %+v", w)
	}

	// the next session finds the verified copy: no wait, no download
	fetched.Store(0)
	m2 := NewManager(ManagerConfig{Dir: dir, Fetch: fetch, FetchOnDemand: true})
	defer m2.Close()
	m2.Configure(true, []string{"tt"})
	waitReady(t, m2)
	if w := m2.AllowDownloads(); len(w) != 0 || fetched.Load() != 0 {
		t.Errorf("a profile dictionary was downloaded again: %+v, %d fetches", w, fetched.Load())
	}

	// a tampered download is still refused after AllowDownloads
	bad := NewManager(ManagerConfig{FetchOnDemand: true, Fetch: func(context.Context, string, int64) ([]byte, error) { return []byte("x"), nil }})
	defer bad.Close()
	bad.Configure(true, []string{"tt"})
	waitState(t, bad, LangWaiting)
	bad.AllowDownloads()
	waitState(t, bad, LangFailed)
	if bad.Checker() != nil {
		t.Errorf("unverified download accepted")
	}
}

// A system dictionary needs no download: nothing waits.
func TestManagerFetchOnDemandSystemDict(t *testing.T) {
	withTestCatalog(t)
	sys := t.TempDir()
	writeSystemPair(t, sys, "tt_TT")
	var fetched atomic.Int32
	m := NewManager(ManagerConfig{ExtraDirs: []string{sys}, FetchOnDemand: true, Fetch: func(context.Context, string, int64) ([]byte, error) {
		fetched.Add(1)
		return nil, errors.New("no network")
	}})
	defer m.Close()
	m.Configure(true, []string{"tt"})
	waitReady(t, m)
	if w := m.AllowDownloads(); len(w) != 0 || fetched.Load() != 0 {
		t.Errorf("system dictionary present, yet %+v waited and %d fetches", w, fetched.Load())
	}
}

// writeSystemPair writes testAff/testDic as dir/stem.aff and .dic (a
// system Hunspell directory).
func writeSystemPair(t *testing.T, dir, stem string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, stem+".aff"), []byte(testAff), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stem+".dic"), []byte(testDic), 0o644); err != nil {
		t.Fatal(err)
	}
}
