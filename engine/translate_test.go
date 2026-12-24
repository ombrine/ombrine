package engine

import (
	"strings"
	"testing"
	"time"

	"browser/dom"
)

// In-page translation (translate.go): block extraction, placeholders,
// writing translations as plain text, restoring originals, new content.

func xlLoad(t *testing.T, html string) (*testPage, uint64) {
	t.Helper()
	html = strings.Replace(html, "<!doctype html>", "<!doctype html><meta charset=utf-8>", 1)
	s := newServer(t, map[string]string{"/p": html})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	info := xlInfoOf(tp)
	if !info.Allowed || info.Doc == 0 {
		t.Fatalf("page not translatable: %+v", info)
	}
	return tp, info.Doc
}

func xlInfoOf(tp *testPage) TranslatePageInfo {
	tp.t.Helper()
	ch := make(chan TranslatePageInfo, 1)
	tp.TranslateInfo(func(i TranslatePageInfo) { ch <- i })
	select {
	case i := <-ch:
		return i
	case <-time.After(testTimeout):
		tp.t.Fatal("TranslateInfo timed out")
	}
	return TranslatePageInfo{}
}

func xlNextOf(tp *testPage, doc uint64, n, chars int) TranslateBatch {
	tp.t.Helper()
	ch := make(chan TranslateBatch, 1)
	tp.TranslateNext(doc, n, chars, func(b TranslateBatch) { ch <- b })
	select {
	case b := <-ch:
		return b
	case <-time.After(testTimeout):
		tp.t.Fatal("TranslateNext timed out")
	}
	return TranslateBatch{}
}

func xlApplyOf(tp *testPage, doc uint64, tr map[int]string, failed []int) TranslateBatch {
	tp.t.Helper()
	ch := make(chan TranslateBatch, 1)
	tp.TranslateApply(doc, tr, failed, func(b TranslateBatch) { ch <- b })
	select {
	case b := <-ch:
		return b
	case <-time.After(testTimeout):
		tp.t.Fatal("TranslateApply timed out")
	}
	return TranslateBatch{}
}

// xlTextOf returns the text content of the element with id.
func xlTextOf(tp *testPage, id string) string {
	var s string
	tp.do(func(d *Doc) {
		if n := d.Document().GetElementByID(id); n != nil {
			s = n.TextContent()
		}
	})
	return s
}

func xlAttr(tp *testPage, id, name string) string {
	var s string
	tp.do(func(d *Doc) {
		if n := d.Document().GetElementByID(id); n != nil {
			s = n.GetAttr(name)
		}
	})
	return s
}

func xlElements(tp *testPage) int {
	n := 0
	tp.do(func(d *Doc) {
		var walk func(x *dom.Node)
		walk = func(x *dom.Node) {
			for c := x.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == dom.ElementNode {
					n++
				}
				walk(c)
			}
		}
		walk(&d.Document().Node)
	})
	return n
}

// xlFind returns the block whose text contains s.
func xlFind(t *testing.T, b TranslateBatch, s string) TranslateBlock {
	t.Helper()
	for _, bl := range b.Blocks {
		if strings.Contains(bl.Text, s) {
			return bl
		}
	}
	var all []string
	for _, bl := range b.Blocks {
		all = append(all, bl.Text)
	}
	t.Fatalf("no block with %q in %q", s, all)
	return TranslateBlock{}
}

const xlPage = `<!doctype html><html lang="fr"><head><title>Accueil</title>
<style>body{margin:0;font:16px/20px sans-serif}</style></head><body>
<h1 id=h>Bienvenue sur notre site</h1>
<p id=p1>Bonjour <a href="/x" id=a1>le monde</a> et <b>merci <i>beaucoup</i></b>&nbsp;!</p>
<p id=p2>Le produit <span class="notranslate" id=brand>Ombrine Pro</span> coûte <code>10 €</code> par mois.</p>
<p id=p3 translate="no">Ne pas traduire ce paragraphe.</p>
<div id=ce contenteditable>Texte modifiable par l'utilisateur.</div>
<pre id=pre>du code préformaté</pre>
<script>var x = "ne pas traduire le script";</script>
<img id=img alt="Une photo de la mer" src="data:,">
<input id=in placeholder="Votre adresse" value="tapé par vous">
<input id=pw type=password placeholder="Mot de passe">
<input id=sub type=submit value="Envoyer le formulaire">
<textarea id=ta>texte de la zone</textarea>
<p id=p4 title="Une bulle d'aide">Un deuxième paragraphe<br>sur deux lignes.</p>
</body></html>`

func TestTranslateBlocks(t *testing.T) {
	tp, doc := xlLoad(t, xlPage)
	info := xlInfoOf(tp)
	if info.Lang != "fr" || info.LangFrom != "html" {
		t.Errorf("language %q from %q", info.Lang, info.LangFrom)
	}
	b := xlNextOf(tp, doc, 100, 20000)
	if b.Err != "" {
		t.Fatal(b.Err)
	}
	if bl := xlFind(t, b, "Bonjour"); bl.Text != "Bonjour <g1>le monde</g1> et <g2>merci <g3>beaucoup</g3></g2>\u00a0!" || bl.Plain {
		t.Errorf("p1 block %q (plain %v)", bl.Text, bl.Plain)
	}
	if bl := xlFind(t, b, "Le produit"); bl.Text != "Le produit <x1/> coûte <x2/> par mois." {
		t.Errorf("p2 block %q", bl.Text)
	}
	if bl := xlFind(t, b, "deuxième"); bl.Text != "Un deuxième paragraphe<x1/>sur deux lignes." {
		t.Errorf("p4 block %q", bl.Text)
	}
	if bl := xlFind(t, b, "Bienvenue"); bl.Text != "Bienvenue sur notre site" {
		t.Errorf("h1 block %q", bl.Text)
	}
	for _, want := range []string{"Une photo de la mer", "Votre adresse", "Envoyer le formulaire", "Une bulle d'aide"} {
		if bl := xlFind(t, b, want); bl.Text != want || !bl.Plain {
			t.Errorf("block %q plain=%v, want %q", bl.Text, bl.Plain, want)
		}
	}
	for _, bl := range b.Blocks {
		for _, bad := range []string{"Ombrine Pro", "10 €", "Ne pas traduire", "modifiable", "préformaté", "script", "tapé par vous", "Mot de passe", "zone", "Accueil"} {
			if strings.Contains(bl.Text, bad) {
				t.Errorf("block %q holds %q", bl.Text, bad)
			}
		}
	}
	// handed out once
	if b2 := xlNextOf(tp, doc, 100, 20000); len(b2.Blocks) != 0 {
		t.Errorf("blocks handed out again: %+v", b2.Blocks)
	}
	// a stale document id
	if b3 := xlNextOf(tp, doc+1000, 10, 1000); b3.Err == "" {
		t.Error("another document's blocks")
	}
}

func TestTranslateApplyRestore(t *testing.T) {
	tp, doc := xlLoad(t, xlPage)
	before := xlElements(tp)
	b := xlNextOf(tp, doc, 100, 20000)
	tr := map[int]string{}
	var failed []int
	for _, bl := range b.Blocks {
		switch {
		case strings.HasPrefix(bl.Text, "Bonjour"):
			tr[bl.ID] = "Hello <g1>world</g1> and <g2>thank you <g3>very much</g3></g2>!"
		case strings.HasPrefix(bl.Text, "Le produit"):
			// placeholders mangled: the whole block in one text node
			tr[bl.ID] = "The product <x1/> costs per month."
		case strings.HasPrefix(bl.Text, "Bienvenue"):
			// markup and script from the model stay text
			tr[bl.ID] = `<script>alert(1)</script><img src=x onerror=alert(2)>Welcome`
		case strings.HasPrefix(bl.Text, "Un deuxième"):
			tr[bl.ID] = "A second paragraph<x1/>on two lines."
		case bl.Text == "Une photo de la mer":
			tr[bl.ID] = "A photo of the sea"
		case bl.Text == "Envoyer le formulaire":
			tr[bl.ID] = "Send the form"
		case bl.Text == "Votre adresse":
			failed = append(failed, bl.ID)
		}
	}
	r := xlApplyOf(tp, doc, tr, failed)
	if r.Err != "" || r.Done != len(tr) || r.Failed != len(failed) {
		t.Errorf("apply: %+v", r)
	}
	if got := xlTextOf(tp, "p1"); got != "Hello world and thank you very much!" {
		t.Errorf("p1 %q", got)
	}
	if got := xlTextOf(tp, "a1"); got != "world" {
		t.Errorf("link text %q", got)
	}
	if got := xlTextOf(tp, "p2"); got != "The product costs per month.Ombrine Pro10 €" {
		t.Errorf("p2 %q", got)
	}
	if got := xlTextOf(tp, "brand"); got != "Ombrine Pro" {
		t.Errorf("notranslate span %q", got)
	}
	if got := xlTextOf(tp, "h"); got != `<script>alert(1)</script><img src=x onerror=alert(2)>Welcome` {
		t.Errorf("h1 %q", got)
	}
	if got := xlTextOf(tp, "p4"); got != "A second paragraphon two lines." {
		t.Errorf("p4 %q", got)
	}
	if got := xlAttr(tp, "img", "alt"); got != "A photo of the sea" {
		t.Errorf("alt %q", got)
	}
	if got := xlAttr(tp, "sub", "value"); got != "Send the form" {
		t.Errorf("submit %q", got)
	}
	if got := xlAttr(tp, "in", "placeholder"); got != "Votre adresse" {
		t.Errorf("failed placeholder %q", got)
	}
	if after := xlElements(tp); after != before {
		t.Errorf("elements %d -> %d: the translation made markup", before, after)
	}
	var typed string
	tp.do(func(d *Doc) { typed = d.Document().GetElementByID("in").Value() })
	if typed != "tapé par vous" {
		t.Errorf("field value %q", typed)
	}
	if i := xlInfoOf(tp); !i.Active || i.Original {
		t.Errorf("info %+v", i)
	}
	// show the original, then the translation again
	tp.TranslateShow(doc, true)
	if got := xlTextOf(tp, "p1"); got != "Bonjour le monde et merci beaucoup\u00a0!" {
		t.Errorf("original p1 %q", got)
	}
	if got := xlAttr(tp, "img", "alt"); got != "Une photo de la mer" {
		t.Errorf("original alt %q", got)
	}
	if got := xlTextOf(tp, "h"); got != "Bienvenue sur notre site" {
		t.Errorf("original h1 %q", got)
	}
	if i := xlInfoOf(tp); !i.Original {
		t.Errorf("info %+v", i)
	}
	if b := xlNextOf(tp, doc, 10, 1000); len(b.Blocks) != 0 {
		t.Error("blocks handed out while the original is shown")
	}
	tp.TranslateShow(doc, false)
	if got := xlTextOf(tp, "p1"); got != "Hello world and thank you very much!" {
		t.Errorf("translated again %q", got)
	}
	// stop: originals back, state gone
	tp.TranslateStop(doc)
	if got := xlTextOf(tp, "p4"); got != "Un deuxième paragraphesur deux lignes." {
		t.Errorf("stopped p4 %q", got)
	}
	if i := xlInfoOf(tp); i.Active {
		t.Errorf("still active %+v", i)
	}
}

func TestTranslateReorderedPlaceholdersFallBack(t *testing.T) {
	tp, doc := xlLoad(t, `<!doctype html><p id=p>La <a id=a>maison</a> de <b id=b>Marie</b> est grande.</p>`)
	b := xlNextOf(tp, doc, 10, 10000)
	bl := xlFind(t, b, "maison")
	if bl.Text != "La <g1>maison</g1> de <g2>Marie</g2> est grande." {
		t.Fatalf("block %q", bl.Text)
	}
	xlApplyOf(tp, doc, map[int]string{bl.ID: "<g2>Marie</g2>'s <g1>house</g1> is big."}, nil)
	if got := xlTextOf(tp, "p"); got != "Marie's house is big." {
		t.Errorf("fallback %q", got)
	}
	if got := xlTextOf(tp, "a"); got != "" {
		t.Errorf("link kept text %q", got)
	}
	tp.TranslateShow(doc, true)
	if got := xlTextOf(tp, "p"); got != "La maison de Marie est grande." {
		t.Errorf("restored %q", got)
	}
}

func TestTranslateGapWithoutNode(t *testing.T) {
	// "Click here to continue" -> the text before the link has no node of
	// its own: it goes into the next one, in order
	tp, doc := xlLoad(t, `<!doctype html><p id=p><a id=a>Cliquez ici</a> pour continuer.</p>`)
	b := xlNextOf(tp, doc, 10, 10000)
	bl := xlFind(t, b, "Cliquez")
	xlApplyOf(tp, doc, map[int]string{bl.ID: "To continue, <g1>click here</g1>."}, nil)
	if got := xlTextOf(tp, "p"); got != "To continue, click here." {
		t.Errorf("text %q", got)
	}
}

func TestTranslateNewContentAndCache(t *testing.T) {
	tp, doc := xlLoad(t, `<!doctype html><body><p id=p>Bonjour tout le monde.</p><div id=box></div></body>`)
	b := xlNextOf(tp, doc, 10, 10000)
	bl := xlFind(t, b, "Bonjour")
	xlApplyOf(tp, doc, map[int]string{bl.ID: "Hello everyone."}, nil)
	called := make(chan struct{}, 4)
	tp.TranslateWatch(doc, func() { called <- struct{}{} })
	// the page adds content
	tp.do(func(d *Doc) {
		box := d.Document().GetElementByID("box")
		p := d.Document().CreateElement("p")
		p.SetAttribute("id", "new")
		p.AppendChild(d.Document().CreateTextNode("Un nouveau paragraphe."))
		box.AppendChild(p)
	})
	select {
	case <-called:
	case <-time.After(testTimeout):
		t.Fatal("the watch function was not called")
	}
	b = xlNextOf(tp, doc, 10, 10000)
	if len(b.Blocks) != 1 || b.Blocks[0].Text != "Un nouveau paragraphe." {
		t.Fatalf("new blocks %+v", b.Blocks)
	}
	xlApplyOf(tp, doc, map[int]string{b.Blocks[0].ID: "A new paragraph."}, nil)
	if got := xlTextOf(tp, "new"); got != "A new paragraph." {
		t.Errorf("new %q", got)
	}
	// the page re-creates a paragraph it had: translated from the cache
	tp.do(func(d *Doc) {
		box := d.Document().GetElementByID("box")
		p := d.Document().CreateElement("p")
		p.SetAttribute("id", "again")
		p.AppendChild(d.Document().CreateTextNode("Un nouveau paragraphe."))
		box.AppendChild(p)
	})
	b = xlNextOf(tp, doc, 10, 10000)
	if len(b.Blocks) != 0 {
		t.Errorf("cached block sent again: %+v", b.Blocks)
	}
	if got := xlTextOf(tp, "again"); got != "A new paragraph." {
		t.Errorf("cached %q", got)
	}
	// the page changes a translated text node: its text is the page's
	tp.do(func(d *Doc) { d.Document().GetElementByID("p").FirstChild.SetData("Au revoir.") })
	b = xlNextOf(tp, doc, 10, 10000)
	if len(b.Blocks) != 1 || b.Blocks[0].Text != "Au revoir." {
		t.Errorf("changed blocks %+v", b.Blocks)
	}
	tp.TranslateShow(doc, true)
	if got := xlTextOf(tp, "p"); got != "Au revoir." {
		t.Errorf("page's own text %q", got)
	}
}

func TestTranslateNotAllowed(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load("about:blank")
	if i := xlInfoOf(tp); i.Allowed {
		t.Errorf("about:blank allowed: %+v", i)
	}
	if b := xlNextOf(tp, xlInfoOf(tp).Doc, 10, 1000); b.Err == "" {
		t.Error("blocks from about:blank")
	}
}

func TestTranslateBounds(t *testing.T) {
	// a huge flat page: bounded blocks, no hang
	var sb strings.Builder
	sb.WriteString("<!doctype html><body>")
	for i := 0; i < 8000; i++ {
		sb.WriteString("<p>Phrase numéro un deux trois</p>")
	}
	// deep inline nesting and many placeholders
	sb.WriteString("<p>")
	for i := 0; i < 300; i++ {
		sb.WriteString("<span>mot ")
	}
	sb.WriteString("</p>")
	tp, doc := xlLoad(t, sb.String())
	total := 0
	for i := 0; i < 200; i++ {
		b := xlNextOf(tp, doc, 200, 64<<10)
		if len(b.Blocks) == 0 {
			break
		}
		total += len(b.Blocks)
		var failed []int
		for _, bl := range b.Blocks {
			failed = append(failed, bl.ID)
		}
		xlApplyOf(tp, doc, nil, failed)
	}
	if total == 0 || total > xlMaxBlocks {
		t.Errorf("%d blocks", total)
	}
}

func TestTranslateSplitHostile(t *testing.T) {
	bl := &xlBlock{toks: []xlTok{{'o', 1}, {'c', 1}}}
	a, b2, c := &dom.Node{Type: dom.TextNode, Data: "Un "}, &dom.Node{Type: dom.TextNode, Data: "lien"}, &dom.Node{Type: dom.TextNode, Data: " ici"}
	bl.slots = []*dom.Node{a, b2, c}
	bl.gaps = [][]*dom.Node{{a}, {b2}, {c}}
	bl.cur = []string{a.Data, b2.Data, c.Data}
	for _, reply := range []string{
		"", "<g1>", "</g1><g1>", "<g1><g1></g1></g1>", "<g99>x</g99>", "<x1/>", "<g1 >A</g1 > link",
		"<G1>A</G1> link", strings.Repeat("<g1>", 1000), "<script>x</script>", "\x00\x01<g1>a\u202e</g1>b",
	} {
		out := xlSplit(bl, xlCutTranslation(reply, "Un <g1>lien</g1> ici"))
		if len(out) != 3 {
			t.Fatalf("%q: %d parts", reply, len(out))
		}
		for _, s := range out {
			if strings.ContainsAny(s, "\x00\x01") {
				t.Errorf("%q: control characters kept: %q", reply, s)
			}
		}
	}
	if out := xlSplit(bl, "A <G1>link</G1> here"); out[0] != "A " || out[1] != "link" || out[2] != " here" {
		t.Errorf("split %q", out)
	}
	if out := xlSplit(bl, "A <g1>link</g1> here <x5/>"); out[1] != "" || !strings.Contains(out[0], "A link here") {
		t.Errorf("fallback %q", out)
	}
}

func TestDetectLanguage(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"Le chat est sur la table et il dort dans la cuisine avec les enfants qui sont en vacances pour une semaine.", "fr"},
		{"The cat is on the table and it sleeps in the kitchen with the children, who are on holiday for a week.", "en"},
		{"Die Katze ist auf dem Tisch und sie schläft in der Küche mit den Kindern, die nicht in der Schule sind.", "de"},
		{"El gato está en la mesa y duerme en la cocina con los niños que están de vacaciones por una semana.", "es"},
		{"猫はテーブルの上にいて、子供たちと一緒に台所で寝ています。子供たちは一週間の休暇中です。", "ja"},
		{"Кошка на столе, и она спит на кухне с детьми, которые на каникулах на неделю.", "ru"},
		{"고양이는 탁자 위에 있고 일주일 동안 휴가 중인 아이들과 함께 부엌에서 자고 있습니다.", "ko"},
		{"ok", ""},
	} {
		if got, _ := DetectLanguage(c.text); got != c.want {
			t.Errorf("DetectLanguage(%.30q) = %q, want %q", c.text, got, c.want)
		}
	}
}

func TestTranslatePageLangDetected(t *testing.T) {
	// a template's lang="en" over French text: the text wins
	tp, _ := xlLoad(t, `<!doctype html><html lang="en"><body><p>Le chat est sur la table et il dort dans la cuisine avec les enfants qui sont en vacances pour une semaine. Nous avons une maison dans le sud de la France et nous y allons pour les vacances avec les enfants.</p></body></html>`)
	if i := xlInfoOf(tp); i.Lang != "fr" || i.LangFrom != "detected" {
		t.Errorf("lang %q from %q", i.Lang, i.LangFrom)
	}
}
