package download

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Regression tests for G5 of the 2026-12-24 fuzz-gap static review: when
// hard links failed, finishFile checked that the target did not exist and
// then renamed over it, so a file created in between was replaced.

// Many writers finalize to one name at once: exactly one wins, the others
// fail with os.ErrExist and the winner's content is never replaced.
func TestMoveNoReplaceConcurrent(t *testing.T) {
	for name, move := range map[string]func(string, string) error{
		"moveNoReplace": moveNoReplace,
		"copyNoReplace": copyNoReplace,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "file.bin")
			const n = 16
			errs := make([]error, n)
			var start, wg sync.WaitGroup
			start.Add(1)
			for i := 0; i < n; i++ {
				tmp := filepath.Join(dir, fmt.Sprintf("w%d.part", i))
				if err := os.WriteFile(tmp, []byte(fmt.Sprintf("writer %d", i)), 0o644); err != nil {
					t.Fatal(err)
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					start.Wait()
					errs[i] = move(tmp, target)
				}()
			}
			start.Done()
			wg.Wait()
			winner := -1
			for i, err := range errs {
				switch {
				case err == nil:
					if winner >= 0 {
						t.Fatalf("writers %d and %d both finalized", winner, i)
					}
					winner = i
				case !errors.Is(err, os.ErrExist):
					t.Errorf("writer %d: %v, want os.ErrExist", i, err)
				}
			}
			if winner < 0 {
				t.Fatal("no writer finalized")
			}
			got, err := os.ReadFile(target)
			if err != nil || string(got) != fmt.Sprintf("writer %d", winner) {
				t.Errorf("target = %q, %v; want writer %d", got, err, winner)
			}
			for i := 0; i < n; i++ {
				_, err := os.Stat(filepath.Join(dir, fmt.Sprintf("w%d.part", i)))
				if (i == winner) != os.IsNotExist(err) {
					t.Errorf("writer %d: temporary file state %v", i, err)
				}
			}
		})
	}
}

// On a file system without hard links, another program creating the
// target between the link attempt and the fallback: the download takes a
// unique name and the other file keeps its content.
func TestFinishFileFallbackNeverOverwrites(t *testing.T) {
	dir := canonical(t.TempDir())
	target := filepath.Join(dir, "report.pdf")
	tmp := target + partialExt
	if err := os.WriteFile(tmp, []byte("download"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := linkFile
	t.Cleanup(func() { linkFile = old })
	raced := false
	linkFile = func(oldname, newname string) error {
		if !raced {
			raced = true
			if err := os.WriteFile(newname, []byte("other program"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: errors.New("operation not supported")}
	}
	m := &Manager{reserved: map[string]bool{}}
	j := &job{m: m}
	final, err := m.finishFile(tmp, dir, "report.pdf", false, j)
	if err != nil {
		t.Fatal(err)
	}
	if final == target {
		t.Fatalf("download finalized over the concurrently created %s", target)
	}
	if b, _ := os.ReadFile(target); string(b) != "other program" {
		t.Errorf("other program's file now holds %q", b)
	}
	if b, _ := os.ReadFile(final); string(b) != "download" {
		t.Errorf("%s holds %q", final, b)
	}
	if j.it.Path != final {
		t.Errorf("item path %q, final %q", j.it.Path, final)
	}
}
