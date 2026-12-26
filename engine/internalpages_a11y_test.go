package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"browser/a11y"
	"browser/profile"
)

func TestBookmarks200ZoomNoHorizontalOverflow(t *testing.T) {
	prof := profile.OpenInMemory()
	defer prof.Close()
	p := NewPage(Config{Width: 1280, Height: 800, DPR: 2, Profile: prof, ScriptingEnabled: true})
	defer p.Close()
	p.Navigate("about:bookmarks")

	deadline := time.Now().Add(5 * time.Second)
	var ready bool
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		p.Do(ctx, func(d *Doc) {
			if d.URL() == "about:bookmarks" && d.Document() != nil && d.Layout() != nil {
				ready = true
			}
		})
		cancel()
		if ready {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !ready {
		t.Fatal("about:bookmarks did not finish laying out")
	}

	var docW, vpW float64
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p.Do(ctx, func(d *Doc) {
		lt := d.Layout()
		docW, _ = lt.DocumentSize()
		vpW = lt.Viewport().W
	})
	if docW > vpW+2 {
		t.Fatalf("about:bookmarks at 200%% zoom (1280x800, DPR=2) overflows horizontally: docW=%.1f > vpW=%.1f", docW, vpW)
	}
}

func TestInternalPagesLandmarksAndCurrent(t *testing.T) {
	prof := profile.OpenInMemory()
	defer prof.Close()

	// about:bookmarks: must have a main landmark and a named folder navigation landmark.
	hub := a11y.NewHub()
	m := hub.NewTree()
	hub.SetRoot(m)
	hub.SetActive(true)
	p := NewPage(Config{Width: 1280, Height: 800, DPR: 1, Profile: prof, ScriptingEnabled: true})
	defer p.Close()
	p.SetAccessibility(m)
	p.Navigate("about:bookmarks")

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.Len() > 10 {
			time.Sleep(100 * time.Millisecond)
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	var hasMain bool
	var navNames []string
	m.Read(func(v a11y.View) {
		var walk func(id a11y.NodeID)
		walk = func(id a11y.NodeID) {
			n := v.Node(id)
			if n == nil {
				return
			}
			if n.Role == a11y.RoleMain {
				hasMain = true
			}
			if n.Role == a11y.RoleNavigation {
				navNames = append(navNames, n.Name)
			}
			for _, c := range n.Children {
				walk(c)
			}
		}
		walk(v.Doc().Root)
	})
	if !hasMain {
		t.Error("about:bookmarks has no main landmark")
	}
	if len(navNames) < 2 {
		t.Fatalf("about:bookmarks nav landmarks: %v, want at least 2", navNames)
	}
	for _, nm := range navNames {
		if strings.TrimSpace(nm) == "" {
			t.Errorf("about:bookmarks has an unnamed navigation landmark: %v", navNames)
		}
	}

	// about:passwords: nav must have an accessible name and mark the Passwords link aria-current="page".
	p.Navigate("about:passwords")
	var navLabel, curAttr string
	var gotPW bool
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		p.Do(ctx, func(d *Doc) {
			if d.URL() == "about:passwords" && d.Document() != nil {
				if nav, _ := d.Document().QuerySelector("header nav"); nav != nil {
					gotPW = true
					navLabel, _ = nav.GetAttribute("aria-label")
					if a, _ := d.Document().QuerySelector(`header nav a[href="about:passwords"]`); a != nil {
						curAttr, _ = a.GetAttribute("aria-current")
					}
				}
			}
		})
		cancel()
		if gotPW {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !gotPW {
		t.Fatal("about:passwords did not load")
	}
	if curAttr != "page" {
		t.Errorf(`about:passwords navigation aria-current=%q, want "page"`, curAttr)
	}
	if strings.TrimSpace(navLabel) == "" {
		t.Error("about:passwords navigation has no aria-label")
	}

	// about:passkeys: nav must have an accessible name and mark the Passkeys link aria-current="page".
	p.Navigate("about:passkeys")
	navLabel, curAttr = "", ""
	gotPK := false
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		p.Do(ctx, func(d *Doc) {
			if d.URL() == "about:passkeys" && d.Document() != nil {
				if nav, _ := d.Document().QuerySelector("header nav"); nav != nil {
					gotPK = true
					navLabel, _ = nav.GetAttribute("aria-label")
					if a, _ := d.Document().QuerySelector(`header nav a[href="about:passkeys"]`); a != nil {
						curAttr, _ = a.GetAttribute("aria-current")
					}
				}
			}
		})
		cancel()
		if gotPK {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !gotPK {
		t.Fatal("about:passkeys did not load")
	}
	if curAttr != "page" {
		t.Errorf(`about:passkeys navigation aria-current=%q, want "page"`, curAttr)
	}
	if strings.TrimSpace(navLabel) == "" {
		t.Error("about:passkeys navigation has no aria-label")
	}
}
