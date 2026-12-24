package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/contentblock"
	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// Procedural cosmetic filters hide what they select, follow DOM changes
// and show elements again when they stop matching.
func TestContentBlockProcedural(t *testing.T) {
	rules := strings.Join([]string{
		"127.0.0.1##div.card:has-text(Sponsored)",
		"127.0.0.1##span.label:upward(2)",
		"127.0.0.1##section:has(> p:has-text(/promo(ted)?/i))",
		"127.0.0.1##.box:not(:has-text(keep))",
		"127.0.0.1##.ov:remove()",
		"127.0.0.1##.st:style(color: red !important)",
		"127.0.0.1#@#.box:not(:has-text(keep))",
		"127.0.0.1##.excepted:has-text(x)",
		"127.0.0.1#@#.excepted:has-text(x)",
	}, "\n") + "\n"
	tp, _ := cbTestPage(t, rules, nil)
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body>
<div id="c1" class="card">News of the day</div>
<div id="c2" class="card"><b>Sponsored</b> content</div>
<div id="up"><div><span class="label">x</span></div></div>
<section id="s1"><p>Promoted story</p></section>
<section id="s2"><div><p>promo nested, not a child</p></div></section>
<div id="b1" class="box">keep me</div>
<div id="ov" class="ov">overlay</div>
<p id="st" class="st">styled</p>
<div id="ex" class="excepted">x</div>
</body>`,
	})
	tp.load(s.URL + "/p")
	tp.waitFor("procedural pass", func(d *Doc) bool { return d.ds.cb.proc.passes > 0 && !hasBox(d, "c2") })
	tp.do(func(d *Doc) {
		for id, want := range map[string]bool{"c1": true, "c2": false, "up": false, "s1": false, "s2": true,
			"b1": true, "ov": false, "st": true, "ex": true} {
			if got := hasBox(d, id); got != want {
				t.Errorf("#%s visible=%v, want %v", id, got, want)
			}
		}
		st := d.Document().GetElementByID("st")
		if cs := d.ds.res.Style(st); cs == nil || cs.GetPropertyValue("color") != "rgb(255, 0, 0)" {
			t.Errorf(":style() not applied: %v", cs.GetPropertyValue("color"))
		}
	})
	// the page changes: the rules follow
	tp.Eval(`document.getElementById("c1").textContent = "Sponsored now";
		document.getElementById("c2").textContent = "plain";`)
	tp.waitFor("re-evaluated", func(d *Doc) bool { return !hasBox(d, "c1") && hasBox(d, "c2") })
	tp.Eval(`var d = document.createElement("div"); d.id = "c3"; d.className = "card"; d.textContent = "Sponsored"; document.body.appendChild(d);`)
	tp.waitFor("inserted card hidden", func(d *Doc) bool {
		n := d.Document().GetElementByID("c3")
		return n != nil && !hasBox(d, "c3")
	})
}

// A page mutating constantly does not make procedural rules run more
// than about every cbProcInterval, and a huge document stops a pass
// within its budget.
func TestContentBlockProceduralBounded(t *testing.T) {
	rules := "127.0.0.1##div:has-text(needle)\n127.0.0.1##div:has(div:has(div:has-text(zzz)))\n"
	tp, _ := cbTestPage(t, rules, nil)
	var b strings.Builder
	b.WriteString("<!doctype html><body>")
	for i := 0; i < 3000; i++ {
		b.WriteString("<div><div><div>hay hay hay</div></div></div>")
	}
	b.WriteString("<div id=n>needle</div></body>")
	s := newServer(t, map[string]string{"/p": b.String()})
	tp.load(s.URL + "/p")
	tp.waitFor("pass", func(d *Doc) bool { return d.ds.cb.proc.passes > 0 })
	tp.Eval(`var i = 0; var iv = setInterval(function(){ document.body.setAttribute("data-x", i++); if (i > 40) clearInterval(iv); }, 10);`)
	tp.waitFor("mutations done", func(d *Doc) bool { return d.Document().Body().GetAttr("data-x") == "40" })
	tp.do(func(d *Doc) {
		if p := d.ds.cb.proc.passes; p > 12 {
			t.Errorf("%d passes for ~0.4 s of mutations", p)
		}
	})
}

// Nested about:blank / srcdoc frames get the page's cosmetic filtering
// at any depth (A9).
func TestContentBlockNestedSrcdocFrames(t *testing.T) {
	tp, _ := cbTestPage(t, "##.ad-box\n", nil)
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body><iframe id="outer" srcdoc='<iframe id="inner" srcdoc="<div id=ad class=ad-box style=width:50px;height:50px>AD</div>"></iframe>'></iframe></body>`,
	})
	tp.load(s.URL + "/p")
	tp.waitFor("frames", func(d *Doc) bool {
		o := d.ds.childFrames()
		return len(o) > 0 && len(o[0].childFrames()) > 0 && o[0].childFrames()[0].doc != nil
	})
	tp.do(func(d *Doc) {
		inner := d.ds.childFrames()[0].childFrames()[0]
		if inner.cb.cosm == nil {
			t.Error("nested srcdoc frame has no cosmetic filtering")
		}
	})
}

// The shield reports blocking as active on a $document block page (B4).
func TestContentBlockBlockPageShield(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<p>evil</p>`))
	}))
	defer srv.Close()
	tp, _ := cbTestPage(t, "||127.0.0.1^$document\n", nil)
	tp.load(srv.URL + "/x")
	tp.idle()
	if n, en, act := tp.ContentBlocking(); !act || !en || n == 0 {
		t.Errorf("block page: ContentBlocking() = %d %v %v", n, en, act)
	}
	// the block page is ours: no picking on it (the shield offers no
	// page tools: ContentBlockLogID is 0)
	if id := tp.ContentBlockLogID(); id != 0 {
		t.Errorf("block page log id %d", id)
	}
	got := make(chan PickInfo, 1)
	tp.PickerSelect(200, 200, func(pi PickInfo) { got <- pi })
	if pi := <-got; pi.OK || len(pi.Filters) > 0 {
		t.Errorf("picker on the block page: %+v", pi)
	}
}

// Sibling and :has() hiding rules follow class changes and insertions,
// and getComputedStyle sees a keyed rule right after the class is set
// (B2).
func TestContentBlockRelationalRules(t *testing.T) {
	rules := "##.ad-marker + div\n127.0.0.1##div.card:has(.sponsored)\n##.late-keyed\n"
	tp, _ := cbTestPage(t, rules, nil)
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body>
<div><span id="m1">m1</span><div id="sib1" style="width:100px;height:50px">sib1</div></div>
<div id="card" class="card" style="width:100px;height:50px"><span>content</span></div>
<div id="k" style="width:100px;height:50px">keyed</div>
</body>`,
	})
	tp.load(s.URL + "/p")
	tp.idle()
	tp.do(func(d *Doc) {
		for _, id := range []string{"sib1", "card", "k"} {
			if !hasBox(d, id) {
				t.Fatalf("#%s hidden at first", id)
			}
		}
	})
	tp.Eval(`document.getElementById("m1").className = "ad-marker";`)
	tp.idle()
	tp.do(func(d *Doc) {
		if hasBox(d, "sib1") {
			t.Error("sibling rule did not follow a class change")
		}
	})
	tp.Eval(`var sp = document.createElement("span"); sp.className = "sponsored"; document.getElementById("card").appendChild(sp);`)
	tp.idle()
	tp.do(func(d *Doc) {
		if hasBox(d, "card") {
			t.Error(":has() rule did not follow an insertion")
		}
	})
	tp.Eval(`var k = document.getElementById("k"); k.className = "late-keyed"; window.dispNow = getComputedStyle(k).display;`)
	if v := evalJS(tp, "window.dispNow"); !strings.Contains(v, "none") {
		t.Errorf("getComputedStyle right after the class change: %s", v)
	}
}

// The element picker works inside same-origin and cross-origin frames,
// and zap mode's undo takes zaps back.
func TestContentBlockPickerFrames(t *testing.T) {
	tp, _ := cbTestPage(t, "", nil)
	other := newServer(t, map[string]string{"/f": `<!doctype html><body style="margin:0"><div id=x class="xo-ad" style="width:120px;height:40px">cross</div></body>`})
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body style="margin:0"><iframe id=same src="/f" style="border:0;width:300px;height:100px"></iframe>` +
			`<iframe id=cross src="` + other.URL + `/f" style="border:0;width:300px;height:100px"></iframe></body>`,
		"/f": `<!doctype html><body style="margin:0"><div id=x class="so-ad" style="width:120px;height:40px">same</div></body>`,
	})
	tp.load(s.URL + "/p")
	tp.waitFor("frames loaded", func(d *Doc) bool {
		fs := d.ds.childFrames()
		if len(fs) != 2 {
			return false
		}
		for _, f := range fs {
			if f.doc == nil || f.doc.GetElementByID("x") == nil || f.layoutTree() == nil {
				return false
			}
		}
		return true
	})
	// the frame showing class cls (frames are ordered by document
	// creation, which depends on which response arrives first)
	frameOf := func(d *Doc, cls string) *docState {
		for _, f := range d.ds.childFrames() {
			if x := f.doc.GetElementByID("x"); x != nil && x.ClassName() == cls {
				return f
			}
		}
		return nil
	}
	pointIn := func(cls string) (int, int) {
		var x, y int
		tp.do(func(d *Doc) {
			f := frameOf(d, cls)
			if f == nil {
				t.Errorf("no frame shows .%s", cls)
				return
			}
			bb, ok := f.layoutTree().BorderBox(f.doc.GetElementByID("x"))
			if !ok {
				t.Error("no box in frame")
				return
			}
			r := agentToViewport(f, bb)
			x, y = int((r.Min.X+5)*d.ds.p.dpr), int((r.Min.Y+5)*d.ds.p.dpr)
		})
		return x, y
	}
	got := make(chan PickInfo, 1)
	for i, cls := range []string{"so-ad", "xo-ad"} {
		x, y := pointIn(cls)
		tp.PickerSelect(x, y, func(pi PickInfo) { got <- pi })
		sel := <-got
		if !sel.OK || !strings.Contains(sel.Label, cls) || len(sel.Filters) == 0 || !strings.HasPrefix(sel.Filters[0], "127.0.0.1##") {
			t.Fatalf("frame %d: %+v", i, sel)
		}
		tp.PickerPreview("127.0.0.1##."+cls, true, func(pi PickInfo) { got <- pi })
		if pv := <-got; pv.Count != 1 {
			t.Errorf("frame %d preview: %+v", i, pv)
		}
		tp.waitFor("hidden in frame", func(d *Doc) bool {
			f := frameOf(d, cls)
			if f == nil {
				return false
			}
			_, ok := f.layoutTree().BorderBox(f.doc.GetElementByID("x"))
			return !ok
		})
		tp.PickerEnd()
	}
	// zap in a frame, then undo
	x, y := pointIn("xo-ad")
	zapped := make(chan bool, 1)
	tp.PickerZap(x, y, func(ok bool) { zapped <- ok })
	if !<-zapped {
		t.Fatal("zap in a cross-origin frame failed")
	}
	tp.PickerUnzap(func(ok bool) { zapped <- ok })
	if !<-zapped {
		t.Error("unzap found nothing")
	}
	tp.PickerUnzap(func(ok bool) { zapped <- ok })
	if <-zapped {
		t.Error("a second unzap took something back")
	}
	tp.waitFor("shown again", func(d *Doc) bool {
		f := frameOf(d, "xo-ad")
		if f == nil {
			return false
		}
		_, ok := f.layoutTree().BorderBox(f.doc.GetElementByID("x"))
		return ok
	})
}

// The starter list answers blocked GPT and analytics scripts with the
// local stand-ins: pages waiting on googletag.cmd or ga()'s hitCallback
// go on (dogfood: "ga is not defined").
func TestContentBlockRedirectStubs(t *testing.T) {
	tp, _ := cbTestPage(t, "", nil)
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><title>start</title>
<script src="http://securepubads.g.doubleclick.net/tag/js/gpt.js"></script>
<script src="http://www.google-analytics.com/analytics.js"></script>
<script>
var out = [];
window.googletag = window.googletag || {cmd: []};
googletag.cmd.push(function() { googletag.defineSlot("/1/x", [300, 250], "ad").addService(googletag.pubads()); googletag.enableServices(); out.push("gpt"); });
ga("create", "UA-1-1", "auto");
ga("send", "pageview", {hitCallback: function() { out.push("ga"); document.title = out.join(" "); }});
</script>`,
	})
	tp.load(s.URL + "/p")
	tp.waitFor("stubs ran", func(d *Doc) bool { return d.Document().Title() == "gpt ga" })
}

// about:blocked offers "Allow this request on this site" and "Disable
// this rule" for blocked requests; the channel only accepts exceptions
// and $badfilter rules (a forged form cannot add a blocking rule).
func TestContentBlockLogFixButtons(t *testing.T) {
	prof := profile.OpenInMemory()
	svc := contentblock.New(contentblock.Options{Dir: t.TempDir(), Rules: "||ads.test^\n"})
	l := netload.NewLoader()
	l.Blocker = svc
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Loader = l })
	s := newServer(t, map[string]string{"/p": `<!doctype html><body><img src="http://ads.test/v/a.png?x=1"></body>`})
	tp.load(s.URL + "/p")
	tp.waitFor("blocked", func(*Doc) bool { n, _, _ := tp.ContentBlocking(); return n == 1 })
	logURL := "about:blocked?page=" + itoa64(tp.ContentBlockLogID())
	tp.load(logURL)
	txt := docText(tp)
	if !strings.Contains(txt, "Allow this request on this site") || !strings.Contains(txt, "Disable this rule everywhere") {
		t.Fatalf("no fix buttons: %s", txt)
	}
	fixForm := func(rule string) func(*dom.Node) bool {
		return func(f *dom.Node) bool {
			for _, el := range f.FormElements() {
				if el.GetAttr("name") == "rule" && el.GetAttr("value") == rule {
					return true
				}
			}
			return false
		}
	}
	// a forged blocking rule is refused
	ipAct(tp, fixForm("@@||ads.test/v/a.png$domain=127.0.0.1"), map[string]string{"rule": "||evil.example^"}, "")
	if strings.Contains(svc.UserRules(), "evil") {
		t.Fatal("the log added a blocking rule")
	}
	tp.load(logURL)
	ipAct(tp, fixForm("@@||ads.test/v/a.png$domain=127.0.0.1"), nil, "")
	if !strings.Contains(svc.UserRules(), "@@||ads.test/v/a.png$domain=127.0.0.1") {
		t.Fatalf("allow rule not added: %q", svc.UserRules())
	}
	if !strings.Contains(docText(tp), "Added") {
		t.Errorf("no confirmation: %s", docText(tp))
	}
	tp.load(logURL)
	ipAct(tp, fixForm("||ads.test^$badfilter"), nil, "")
	if !strings.Contains(svc.UserRules(), "||ads.test^$badfilter") {
		t.Fatalf("badfilter not added: %q", svc.UserRules())
	}
}

// Picking a page-covering fixed dialog proposes undoing the scroll lock;
// zapping it undoes the lock at once (dogfood: consent walls left the
// page unable to scroll). Generated ids are not proposed first.
func TestContentBlockPickerModal(t *testing.T) {
	tp, _ := cbTestPage(t, "", nil)
	s := newServer(t, map[string]string{"/p": `<!doctype html><html style="overflow:hidden"><body style="margin:0;overflow:hidden !important">
<div style="height:3000px">article</div>
<div id="sp_message_container_1533641" style="position:fixed;inset:0;background:#0008"><div id=box style="margin:100px auto;width:300px;height:200px;background:white">We value your privacy</div></div>
</body></html>`})
	tp.load(s.URL + "/p")
	tp.idle()
	var x, y int
	tp.do(func(d *Doc) {
		dpr := d.ds.p.dpr
		x, y = int(10*dpr), int(10*dpr) // the backdrop
	})
	got := make(chan PickInfo, 1)
	tp.PickerSelect(x, y, func(i PickInfo) { got <- i })
	sel := <-got
	if !sel.OK || !sel.Modal || len(sel.Unlock) != 2 || !strings.HasPrefix(sel.Unlock[0], "127.0.0.1##html:style(overflow: auto") {
		t.Fatalf("modal pick: %+v", sel)
	}
	if strings.Contains(sel.Filters[0], "1533641") {
		t.Errorf("a generated id proposed first: %q", sel.Filters)
	}
	for _, f := range append(sel.Unlock, sel.Filters...) {
		if st, msg := contentblock.CheckRule(f); st != contentblock.RuleOK {
			t.Errorf("%q: %v %s", f, st, msg)
		}
	}
	zapped := make(chan bool, 1)
	tp.PickerZap(x, y, func(ok bool) { zapped <- ok })
	if !<-zapped {
		t.Fatal("zap failed")
	}
	tp.waitFor("scroll unlocked", func(d *Doc) bool {
		cs := d.ds.res.Style(d.Document().Body())
		return cs != nil && cs.GetPropertyValue("overflow-y") == "auto"
	})
	// a small fixed box is no modal
	tp.load(s.URL + "/p")
	tp.idle()
	tp.do(func(d *Doc) {
		box := d.Document().GetElementByID("box")
		if d.ds.pickModal(box) {
			t.Error("a 300x200 box counted as page-covering")
		}
	})
}
