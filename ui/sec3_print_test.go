package ui

// Security review 3, print preview (PS-2, PS-3, PS-4) with the real
// engine.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

type sec3Print struct {
	*printHarness
	jobs chan PrintJob
}

// sec3PrintStart runs a browser on pages (path -> html) with the real
// engine and scripting. printer: offer printer "ipp:office", remembered
// as the last destination.
func sec3PrintStart(t *testing.T, pages map[string]string, printer bool, delay time.Duration) *sec3Print {
	z := &sec3Print{jobs: make(chan PrintJob, 8)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(c))
	}))
	t.Cleanup(srv.Close)
	oldAsk := printAskWhere
	printAskWhere = false
	t.Cleanup(func() { printAskWhere = oldAsk })
	oldPrinters, oldDelay := Printers, printActivationDelay
	printActivationDelay = delay
	Printers = nil
	if printer {
		Printers = func(ctx context.Context) ([]PrintDestination, error) {
			return []PrintDestination{{ID: "ipp:office", Name: "Office laser", MaxCopies: 10,
				Send: func(ctx context.Context, pdf []byte, job PrintJob) error {
					z.jobs <- job
					return nil
				}}}, nil
		}
	}
	t.Cleanup(func() { Printers, printActivationDelay = oldPrinters, oldDelay })
	dir := t.TempDir()
	prefs := profile.DefaultPrefs()
	prefs.DownloadDir = dir
	prof := profile.OpenInMemoryWithPrefs(prefs, nil)
	if printer {
		if err := prof.Prefs().SetExtra(prefsPrintKey, []byte(`{"dest":"ipp:office"}`)); err != nil {
			t.Fatal(err)
		}
	}
	win := headless.New(1000, 700)
	h := &printHarness{t: t, win: win, dir: dir, done: make(chan error, 1),
		img: win.Image, inj: func(e platform.Event) { win.Inject(e) }}
	started := make(chan *Browser, 1)
	go func() {
		h.done <- run(Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true}, func(b *Browser) { started <- b })
	}()
	h.b = <-started
	z.printHarness = h
	printWaitFor(t, "title", func() bool { return strings.Contains(win.Title(), "sec3") })
	return z
}

func (z *sec3Print) keyDown(k string) { z.inj(platform.KeyEvent{Key: k, Down: true}) }

func (z *sec3Print) waitRendered() {
	printWaitFor(z.t, "preview rendered", func() bool {
		var ok bool
		printOnUI(z.b, func() {
			p := z.b.cur().print
			ok = p != nil && !p.loading && len(p.pages) > 0
		})
		return ok
	})
}

func (z *sec3Print) files() []string {
	ents, _ := os.ReadDir(z.dir)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// PS-3: a page calls print() from its Enter handler; further Enter presses
// (a held or hammered key) must not print to the remembered printer.
func TestSec3PrintKeyjack(t *testing.T) {
	z := sec3PrintStart(t, map[string]string{"/": `<!doctype html><title>sec3 Hold ENTER</title><body><p>Hold ENTER</p>
<script>addEventListener('keydown', e => { if (e.key === 'Enter') window.print() });</script>`}, true, 500*time.Millisecond)
	defer z.quit()
	time.Sleep(200 * time.Millisecond)
	z.keyDown("Enter") // reaches the page: it calls print()
	printWaitFor(t, "preview opened by the page", z.open)
	printWaitFor(t, "printer selected", func() bool {
		var ok bool
		printOnUI(z.b, func() { p := z.b.cur().print; ok = p != nil && p.destIdx == 1 })
		return ok
	})
	z.waitRendered()
	for i := 0; i < 8; i++ { // hammered Enter, 100 ms apart
		z.keyDown("Enter")
		time.Sleep(100 * time.Millisecond)
	}
	select {
	case job := <-z.jobs:
		t.Fatalf("Enter presses meant for the page printed %q", job.Title)
	case <-time.After(300 * time.Millisecond):
	}
	if !z.open() {
		t.Fatal("preview closed")
	}
	// a deliberate press after a pause prints
	time.Sleep(600 * time.Millisecond)
	z.keyDown("Enter")
	select {
	case <-z.jobs:
	case <-time.After(10 * time.Second):
		t.Fatal("a deliberate Enter did not print")
	}
}

// PS-2: the page navigates itself while the preview is open: the preview
// closes and nothing is saved.
func TestSec3PrintAfterNavigation(t *testing.T) {
	z := sec3PrintStart(t, map[string]string{
		"/": `<!doctype html><title>sec3 Coupon</title><body><h1>Coupon</h1>
<script>addEventListener('beforeprint', () => setTimeout(() => { location.href = '/other' }, 400));</script>`,
		"/other": `<!doctype html><title>Different document</title><h1>not what was previewed</h1>`}, false, 0)
	defer z.quit()
	z.key("p", "p", accelMod())
	z.waitRendered()
	printWaitFor(t, "page navigated itself", func() bool {
		return strings.HasPrefix(z.win.(interface{ Title() string }).Title(), "Different")
	})
	z.keyDown("Enter")
	printWaitFor(t, "preview closed", func() bool { return !z.open() })
	time.Sleep(300 * time.Millisecond)
	if f := z.files(); len(f) != 0 {
		t.Fatalf("saved %q after the page navigated", f)
	}
}

// PS-2: the page swaps its content after the preview was shown; Save
// writes the previewed document.
func TestSec3PrintSwapAfterPreview(t *testing.T) {
	z := sec3PrintStart(t, map[string]string{"/": `<!doctype html><title>sec3 Receipt</title><body><h1>One harmless page</h1>
<script>
addEventListener('beforeprint', () => setTimeout(() => {
  document.title = 'SWAPPED';
  let s = '';
  for (let i = 0; i < 40; i++) s += '<div style="break-after:page">page '+i+'</div>';
  document.body.innerHTML = s;
}, 600));
</script>`}, false, 0)
	defer z.quit()
	z.key("p", "p", accelMod())
	z.waitRendered()
	printWaitFor(t, "swap", func() bool { return strings.HasPrefix(z.win.(interface{ Title() string }).Title(), "SWAPPED") })
	z.keyDown("Enter")
	printWaitFor(t, "saved", func() bool { return !z.open() && len(z.files()) > 0 })
	f := z.files()
	if len(f) != 1 || f[0] != "sec3 Receipt.pdf" {
		t.Fatalf("saved %q", f)
	}
	b, _ := os.ReadFile(filepath.Join(z.dir, f[0]))
	if n := len(regexp.MustCompile(`/Type\s*/Page[^s]`).FindAll(b, -1)); n != 1 {
		t.Fatalf("saved PDF has %d pages, the preview showed 1", n)
	}
}

// PS-4: a scripted print() of a page with a huge @page size holds a
// bounded amount of preview bitmaps (before: 3295x3295 per page).
func TestSec3ScriptedPreviewMemory(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><title>sec3 big</title><style>@page{size:50in 50in;margin:0}</style><body>`)
	for i := 0; i < 8; i++ {
		sb.WriteString(`<div style="break-after:page">p</div>`)
	}
	sb.WriteString(`<script>setTimeout(()=>window.print(),100)</script>`)
	z := sec3PrintStart(t, map[string]string{"/": sb.String()}, false, 0)
	defer z.quit()
	printWaitFor(t, "preview opened by the page", z.open)
	z.waitRendered()
	printOnUI(z.b, func() {
		p := z.b.cur().print
		total := 0
		for _, im := range p.pages {
			total += len(im.Pix)
			if im.Rect.Dx()*im.Rect.Dy() > 4<<20+2*(im.Rect.Dx()+im.Rect.Dy()) {
				t.Errorf("preview bitmap %dx%d", im.Rect.Dx(), im.Rect.Dy())
			}
		}
		if total > 192<<20 {
			t.Errorf("preview holds %d MiB", total>>20)
		}
	})
	z.key("Escape", "", 0)
}
