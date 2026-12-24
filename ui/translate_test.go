package ui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"browser/assistant"
	"browser/engine"
)

// In-page translation end to end: a French page translated in place by
// the fake model, the original restored, new content translated,
// notranslate respected, model markup inserted as text, "Always
// translate" (with its notice) translating the next page by itself, and
// "Translate selection". BROWSERGO_AGENT_SHOTS saves screenshots.

const xlTestPage = `<!doctype html><html lang="fr"><head><meta charset="utf-8"><title>Le journal</title>
<style>body{font:16px/1.4 sans-serif;margin:24px}</style></head><body>
<h1 id=h>Les nouvelles du jour</h1>
<p id=p1>Bonjour et bienvenue sur <a href="#x" id=a1>notre site</a> !</p>
<p id=p2 class="notranslate">Marque Ombrine déposée</p>
<p id=p3>Le chat dort sur la table de la cuisine avec les enfants.</p>
<p><input id=q placeholder="Rechercher un article"></p>
<div id=box></div>
</body></html>`

const xlTestPage2 = `<!doctype html><html lang="fr"><head><meta charset="utf-8"><title>Page deux</title></head><body>
<p id=p1>Une deuxième page en français pour les lecteurs du journal.</p></body></html>`

// xlFakeTranslations is the fake model's dictionary (source -> English).
var xlFakeTranslations = map[string]string{
	"Les nouvelles du jour":                                       "Today's <b>news</b>", // markup from the model: must stay text
	"Bonjour et bienvenue sur <g1>notre site</g1> !":              "Hello and welcome to <g1>our site</g1>!",
	"Le chat dort sur la table de la cuisine avec les enfants.":   "The cat sleeps on the kitchen table with the children.",
	"Rechercher un article":                                       "Search for an article",
	"Un nouveau paragraphe ajouté par la page.":                   "A new paragraph added by the page.",
	"Une deuxième page en français pour les lecteurs du journal.": "A second page in French for the newspaper's readers.",
	"Bonjour":    "Hello",
	"Ajouter":    "Add",
	"Le journal": "The newspaper",
}

// xlFakeStep answers a translation call from the dictionary (unknown
// texts come back marked).
func xlFakeStep(t *testing.T) func(string) string {
	return func(body string) string {
		var req struct {
			Tools    []any `json:"tools"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			return fakeText("bad request")
		}
		if len(req.Tools) != 0 {
			t.Error("a translation call offered tools")
		}
		var text strings.Builder
		for _, m := range req.Messages {
			var s string
			if json.Unmarshal(m.Content, &s) == nil {
				text.WriteString(s)
				continue
			}
			var parts []struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(m.Content, &parts)
			for _, p := range parts {
				text.WriteString(p.Text)
			}
		}
		all := text.String()
		if !strings.Contains(all, "untrusted-page-content") {
			t.Error("page text not marked untrusted")
		}
		i, j := strings.Index(all, "[{"), strings.LastIndex(all, "}]")
		if i < 0 || j < i {
			return fakeText("[]")
		}
		var items []assistant.TranslateItem
		if err := json.Unmarshal([]byte(all[i:j+2]), &items); err != nil {
			return fakeText("not json")
		}
		type out struct {
			ID int    `json:"id"`
			T  string `json:"t"`
		}
		var res []out
		for _, it := range items {
			tr, ok := xlFakeTranslations[it.Text]
			if !ok {
				tr = "EN:" + it.Text
			}
			if strings.Contains(all, "into German.") {
				tr = "DE:" + it.Text
			}
			res = append(res, out{it.ID, tr})
		}
		js, _ := json.Marshal(res)
		return fakeText(string(js))
	}
}

func xlElemText(t *testing.T, h *tabsHarness, id string) string {
	t.Helper()
	var s string
	var page *engine.Page
	h.on(func() { page = h.b.cur().page })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	page.Do(ctx, func(d *engine.Doc) {
		if n := d.Document().GetElementByID(id); n != nil {
			s = n.TextContent()
			if n.IsHTMLElement("input") {
				s = n.GetAttr("placeholder")
			}
		}
	})
	return s
}

func TestTranslatePageEndToEnd(t *testing.T) {
	old := permInputDelay
	permInputDelay = 10 * time.Millisecond
	t.Cleanup(func() { permInputDelay = old })
	pages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/deux" {
			io.WriteString(w, xlTestPage2)
			return
		}
		io.WriteString(w, xlTestPage)
	}))
	defer pages.Close()
	fm := &fakeModel{}
	for i := 0; i < 40; i++ {
		fm.steps = append(fm.steps, xlFakeStep(t))
	}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, model.URL)
	s := readAssistSettings(h.b.prof.Prefs())
	s.TranslateTo = "en"
	_ = writeAssistSettings(h.b.prof.Prefs(), s)
	h.on(func() { h.b.setAssistOpen(false); h.b.userAction(h.b.cur()).Navigate(pages.URL + "/") })
	h.waitFor("page loaded", func() bool { c := h.b.cur(); return c.title == "Le journal" && !c.loading })
	h.waitFor("page language", func() bool { c := h.b.cur(); return c.xl != nil && c.xl.info.Lang == "fr" })
	var foreign bool
	h.on(func() { foreign = h.b.xlForeign(h.b.cur()) })
	if !foreign {
		t.Skip("the system language is French: no translate button")
	}
	h.waitFor("translate button", func() bool { return h.b.xlChipShown() })
	if n := fm.xlCalls(); n != 0 {
		t.Fatalf("%d model calls before the user asked", n)
	}
	agentShot(t, h, "translate-before")

	// translate: the button
	h.on(func() { h.b.activateChrome("xlchip") })
	h.waitFor("translated", func() bool {
		r := h.b.cur().xl.run
		if r == nil {
			return false
		}
		v := r.view()
		return !v.busy && v.done >= 4 && v.pending == 0
	})
	for id, want := range map[string]string{
		"h":  "Today's <b>news</b>",
		"p1": "Hello and welcome to our site!",
		"a1": "our site",
		"p2": "Marque Ombrine déposée", // notranslate
		"p3": "The cat sleeps on the kitchen table with the children.",
		"q":  "Search for an article",
	} {
		if got := xlElemText(t, h, id); got != want {
			t.Errorf("#%s = %q, want %q", id, got, want)
		}
	}
	// the model's <b> is text, not an element
	var bold int
	var page *engine.Page
	h.on(func() { page = h.b.cur().page })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	page.Do(ctx, func(d *engine.Doc) { bold = len(d.Document().GetElementsByTagName("b")) })
	cancel()
	if bold != 0 {
		t.Errorf("%d <b> elements: model output became markup", bold)
	}
	var msg string
	var btns []string
	h.on(func() {
		msg, _ = h.b.xlBarState(h.b.cur())
		_, bs := h.b.xlBarState(h.b.cur())
		for _, bt := range bs {
			btns = append(btns, bt.label)
		}
	})
	if !strings.HasPrefix(msg, "Translated · ") || !strings.Contains(msg, "tokens") {
		t.Errorf("bar message %q", msg)
	}
	if strings.Join(btns, "|") != "French to English|Show original|Always translate French|Never translate this site" {
		t.Errorf("bar buttons %q", btns)
	}
	agentShot(t, h, "translate-after")

	// show the original, then the translation again
	time.Sleep(20 * time.Millisecond)
	h.on(func() { h.b.xlBarAction("orig") })
	xlWaitText(t, h, "p3", "Le chat dort sur la table de la cuisine avec les enfants.")
	if got := xlElemText(t, h, "h"); got != "Les nouvelles du jour" {
		t.Errorf("original h1 %q", got)
	}
	agentShot(t, h, "translate-original")
	calls := fm.xlCalls()
	time.Sleep(20 * time.Millisecond)
	h.on(func() { h.b.xlBarAction("orig") })
	xlWaitText(t, h, "p3", "The cat sleeps on the kitchen table with the children.")
	if fm.xlCalls() != calls {
		t.Error("showing the translation again called the model")
	}

	// the page adds content: translated too
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	page.Do(ctx, func(d *engine.Doc) {
		doc := d.Document()
		p := doc.CreateElement("p")
		p.SetAttribute("id", "p4")
		p.AppendChild(doc.CreateTextNode("Un nouveau paragraphe ajouté par la page."))
		doc.GetElementByID("box").AppendChild(p)
	})
	cancel()
	xlWaitText(t, h, "p4", "A new paragraph added by the page.")

	// Translate selection: the popup
	h.on(func() { h.b.xlTranslateSelection(h.b.cur(), pages.URL+"/", "Bonjour", h.b.devPt(200, 200)) })
	h.waitFor("selection translated", func() bool { p := h.b.xl.pop; return p != nil && !p.busy })
	h.on(func() {
		if p := h.b.xl.pop; p.text != "Hello" || p.err != "" {
			t.Errorf("popup %q %q", p.text, p.err)
		}
	})
	agentShot(t, h, "translate-selection")
	h.on(func() { h.b.xlClosePop() })

	// another target language: translated again, remembered
	h.on(func() { h.b.xlLangMenu(h.b.cur(), false) })
	agentShot(t, h, "translate-languages")
	h.on(func() {
		m := h.b.fx.menu
		if m == nil {
			t.Fatal("no language menu")
		}
		var labels []string
		for _, e := range m.entries {
			labels = append(labels, e.label+e.hint)
		}
		got := strings.Join(labels, "|")
		if !strings.HasPrefix(got, "Translate into|") || !strings.Contains(got, "English✓") ||
			!strings.Contains(got, "|More languages|") || !strings.Contains(got, "|Page language: French|") ||
			!strings.Contains(got, "|Always translate French|") || !strings.HasSuffix(got, "|Never translate this site") {
			t.Errorf("language menu %q", got)
		}
		h.b.closeMenus()
		h.b.xlSetTarget(h.b.cur(), "de")
	})
	xlWaitText(t, h, "p3", "DE:Le chat dort sur la table de la cuisine avec les enfants.")
	xlWaitText(t, h, "p4", "DE:Un nouveau paragraphe ajouté par la page.")
	if got := xlElemText(t, h, "p2"); got != "Marque Ombrine déposée" {
		t.Errorf("notranslate after a new target: %q", got)
	}
	s = readAssistSettings(h.b.prof.Prefs())
	if s.TranslateTo != "de" || !slices.Contains(s.TranslateRecent, "de") {
		t.Errorf("target not remembered: %q %q", s.TranslateTo, s.TranslateRecent)
	}
	h.on(func() {
		if tg := h.b.xlTargets(); !slices.Contains(tg, "de") {
			t.Errorf("targets %q", tg)
		}
	})
	// correct the page language: the next request says Italian
	before := fm.xlCalls()
	h.on(func() { h.b.xlSetSource(h.b.cur(), "it") })
	h.waitFor("source corrected", func() bool {
		r := h.b.cur().xl.run
		return r != nil && r.lang == "it" && !r.view().busy && fm.xlCalls() > before
	})
	h.on(func() {
		if msg, bs := h.b.xlBarState(h.b.cur()); bs[0].label != "Italian to German" {
			t.Errorf("after the correction: %q %q", msg, bs[0].label)
		}
	})
	if !strings.Contains(fm.xlLastBody(), "Italian") {
		t.Error("the corrected language was not sent")
	}
	h.on(func() { h.b.xlSetSource(h.b.cur(), "fr"); h.b.xlSetTarget(h.b.cur(), "en") })
	xlWaitText(t, h, "p3", "The cat sleeps on the kitchen table with the children.")

	// Always translate French: the notice first
	time.Sleep(20 * time.Millisecond)
	h.on(func() { h.b.xlBarAction("always") })
	h.on(func() { msg, _ = h.b.xlBarState(h.b.cur()) })
	if !strings.Contains(msg, "pages will be sent to Fake model") {
		t.Errorf("notice %q", msg)
	}
	agentShot(t, h, "translate-always-notice")
	time.Sleep(20 * time.Millisecond)
	h.on(func() { h.b.xlBarAction("confirm") })
	s = readAssistSettings(h.b.prof.Prefs())
	if !s.AlwaysTranslates("fr") || !s.TranslateAutoOK {
		t.Fatalf("always not saved: %+v", s.TranslateAlways)
	}
	// private windows never translate by themselves
	h.on(func() {
		h.b.cfg.Private = true
		if h.b.xlAutoOK(h.b.cur()) {
			t.Error("automatic translation in a private window")
		}
		h.b.cfg.Private = false
	})
	// the next French page translates by itself; the navigation ended the
	// previous translation
	h.on(func() { h.b.userAction(h.b.cur()).Navigate(pages.URL + "/deux") })
	h.waitFor("second page", func() bool { c := h.b.cur(); return c.title == "Page deux" && !c.loading })
	xlWaitText(t, h, "p1", "A second page in French for the newspaper's readers.")

	// Never translate this site: the original comes back, no button
	time.Sleep(20 * time.Millisecond)
	h.on(func() { h.b.xlBarAction("never") })
	xlWaitText(t, h, "p1", "Une deuxième page en français pour les lecteurs du journal.")
	h.waitFor("no translate button", func() bool { return !h.b.xlChipShown() })
	s = readAssistSettings(h.b.prof.Prefs())
	if !s.NeverTranslates("127.0.0.1") {
		t.Errorf("never not saved: %q", s.TranslateNever)
	}
}

func TestTranslateOffWithoutAssistant(t *testing.T) {
	pages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, xlTestPage)
	}))
	defer pages.Close()
	h := startTabs(t, Config{}, false)
	h.on(func() { h.b.userAction(h.b.cur()).Navigate(pages.URL + "/") })
	h.waitFor("page loaded", func() bool { c := h.b.cur(); return c.title == "Le journal" && !c.loading })
	time.Sleep(200 * time.Millisecond)
	h.on(func() {
		if h.b.xlChipShown() {
			t.Error("translate button without an assistant")
		}
		var es []menuEntry
		es = h.b.xlMenuEntry(h.b.cur(), engine.ContextMenu{Selection: "Bonjour", PageURL: pages.URL + "/", FrameURL: pages.URL + "/"}, es)
		if len(es) != 0 {
			t.Error("Translate selection without an assistant")
		}
	})
}

func (f *fakeModel) xlCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

// xlWaitText polls the text of element id (off the UI goroutine).
func xlWaitText(t *testing.T, h *tabsHarness, id, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	got := ""
	for time.Now().Before(deadline) {
		if got = xlElemText(t, h, id); got == want {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("#%s = %q, want %q", id, got, want)
}

func (f *fakeModel) xlLastBody() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) == 0 {
		return ""
	}
	return f.bodies[len(f.bodies)-1]
}
