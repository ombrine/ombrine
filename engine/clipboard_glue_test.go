package engine

import (
	"strings"
	"testing"
)

// The clipboard receiver refuses documents that are no longer active: a
// document navigated away from, a removed frame's document, and documents
// running unload handlers (external review 2026-12-23).
func TestClipboardReceiverNeedsActiveDocument(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<!DOCTYPE html><iframe id=f srcdoc="<p>child</p>"></iframe>`,
		"/b": `<!DOCTYPE html><p>b</p>`,
	})
	clip := &memClipboard{s: "user"}
	tp := newTestPage(t, true, func(c *Config) { c.Clipboard = clip })
	tp.load(s.URL + "/a")
	var top, child webHost
	tp.do(func(d *Doc) {
		top = webHost{d.ds.h}
		for _, c := range d.ds.frames {
			child = webHost{c.h}
		}
		if child.host == nil {
			t.Fatal("no child frame")
		}
		if err := top.WriteClipboard("top"); err != nil || clip.s != "top" {
			t.Fatalf("active document: err %v, clipboard %q", err, clip.s)
		}
		if err := child.WriteClipboard("child"); err != nil || clip.s != "child" {
			t.Fatalf("active frame: err %v, clipboard %q", err, clip.s)
		}
		// unload handlers run with the document still current
		d.ds.unloading = true
		if err := top.WriteClipboard("unloading"); err == nil || clip.s != "child" {
			t.Errorf("unloading document wrote: clipboard %q", clip.s)
		}
		if err := child.WriteClipboard("unloading-child"); err == nil || clip.s != "child" {
			t.Errorf("frame of an unloading document wrote: clipboard %q", clip.s)
		}
		d.ds.unloading = false
		// the frame is removed: its document is torn down
		f := d.ds.doc.GetElementByID("f")
		f.Parent.RemoveChild(f)
		if err := child.WriteClipboard("removed"); err == nil || clip.s != "child" {
			t.Errorf("removed frame wrote: clipboard %q", clip.s)
		}
		if _, err := child.ReadClipboard(); err == nil {
			t.Error("removed frame read the clipboard")
		}
	})
	tp.load(s.URL + "/b")
	tp.waitFor("navigation", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/b") })
	tp.do(func(d *Doc) {
		if err := top.WriteClipboard("old"); err == nil || clip.s != "child" {
			t.Errorf("document navigated away from wrote: clipboard %q", clip.s)
		}
		if err := (webHost{d.ds.h}).WriteClipboard("new"); err != nil || clip.s != "new" {
			t.Errorf("new document: err %v, clipboard %q", err, clip.s)
		}
	})
}
