package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/platform/headless"
)

// TestPrintSaveAsks: Save as PDF opens the save dialog with the
// downloads folder and a fresh name; Escape returns to the preview,
// Enter writes the file and closes the preview.
func TestPrintSaveAsks(t *testing.T) {
	fake := &fakePrint{pages: 2}
	h := startPrintHarness(t, headless.New(1000, 760), fake)
	defer h.quit()
	printAskWhere = true
	// a file of that name exists: the dialog suggests "(1)"
	if err := os.WriteFile(filepath.Join(h.dir, "Quarterly Report_ Q3_2026.pdf"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.key("p", "p", accelMod())
	printWaitFor(t, "preview", func() bool { _, n := fake.last(); return h.open() && n > 0 })
	h.waitShown("preview shown")
	field := func() string {
		var s string
		printOnUI(h.b, func() {
			if d := h.b.dl.save; d != nil {
				s = string(d.field)
			}
		})
		return s
	}
	h.key("Enter", "", 0)
	want := filepath.Join(h.dir, "Quarterly Report_ Q3_2026 (1).pdf")
	printWaitFor(t, "save dialog", func() bool { return field() == want })
	time.Sleep(50 * time.Millisecond)
	printShot(t, h.img(), "print-save-dialog.png")
	h.key("Escape", "", 0)
	printWaitFor(t, "back to the preview", func() bool {
		var ok bool
		printOnUI(h.b, func() { p := h.b.cur().print; ok = p != nil && !p.saving && h.b.dl.save == nil })
		return ok
	})
	if _, err := os.Stat(want); err == nil {
		t.Fatal("saved after cancel")
	}
	h.key("Enter", "", 0)
	printWaitFor(t, "save dialog again", func() bool { return field() == want })
	h.key("Enter", "", 0)
	printWaitFor(t, "saved", func() bool { _, err := os.Stat(want); return err == nil && !h.open() })
	if b, _ := os.ReadFile(want); !strings.HasPrefix(string(b), "%PDF") {
		t.Errorf("saved %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(h.dir, "Quarterly Report_ Q3_2026.pdf")); string(b) != "old" {
		t.Error("existing file replaced")
	}
}
