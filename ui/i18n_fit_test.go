package ui

import (
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/agent"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/netload"
)

// fitCase is a chrome control with labels that must fit in every
// language: open shows it (the state its paint code reads), check
// measures its labels against the space its layout function gives them,
// paint draws it (every label the painter has to elide is reported too),
// close hides it again. onBuf: paint draws into the window buffer (the
// screenshot is taken from it), else into a scratch image.
type fitCase struct {
	name  string
	open  func(b *Browser)
	check func(b *Browser, p *painter, f *fitReport)
	paint func(b *Browser, p *painter)
	close func(b *Browser)
	onBuf bool
}

// fitReport collects the labels that do not fit.
type fitReport struct{ out []string }

// label reports s when it is wider than avail.
func (f *fitReport) label(p *painter, what, s string, avail float64) {
	if w := p.measure(s); w > avail+0.5 {
		f.out = append(f.out, fmt.Sprintf("%s: %q is %.0f px, %.0f px available", what, s, w, avail))
	}
}

// button reports a button label without 4 px on each side.
func (f *fitReport) button(p *painter, what, s string, r geom.Rect) {
	f.label(p, what+" button", s, r.W()-8)
}

// inside reports r when it leaves box.
func (f *fitReport) inside(what string, r, box geom.Rect) {
	if r.Min.X < box.Min.X-0.5 || r.Min.Y < box.Min.Y-0.5 || r.Max.X > box.Max.X+0.5 || r.Max.Y > box.Max.Y+0.5 {
		f.out = append(f.out, fmt.Sprintf("%s %v outside %v", what, r, box))
	}
}

// apart reports two controls that overlap.
func (f *fitReport) apart(what string, a, c geom.Rect) {
	if !a.Intersect(c).Empty() {
		f.out = append(f.out, fmt.Sprintf("%s overlap: %v %v", what, a, c))
	}
}

func fitDialog(kind string, suppress bool) fitCase {
	return fitCase{
		name: "dialog-" + kind,
		open: func(b *Browser) {
			d := &dialogState{req: engine.DialogRequest{Kind: kind, Message: "Hello.", Origin: "https://example.com", OfferSuppress: suppress}}
			d.title = i18n.T("dialog.site_says", "{site} says", "site", "example.com")
			if kind == "beforeunload" {
				unloadDialog(d)
			}
			b.cur().dialog = d
		},
		check: func(b *Browser, p *painter, f *fitReport) {
			d := b.cur().dialog
			l := b.dialogLayout(p, d)
			ok, cancel := d.buttonLabels()
			f.button(p, "OK", ok, l.ok)
			f.inside("OK", l.ok, l.box)
			if !l.cancel.Empty() {
				f.button(p, "Cancel", cancel, l.cancel)
				f.inside("Cancel", l.cancel, l.box)
				f.apart("buttons", l.ok, l.cancel)
			}
			if !l.check.Empty() {
				f.apart("checkbox and buttons", l.check, l.ok)
			}
		},
		paint: func(b *Browser, p *painter) { b.paintDialog(b.cur()) },
		close: func(b *Browser) { b.cur().dialog = nil },
		onBuf: true,
	}
}

func fitAuth() fitCase {
	return fitCase{
		name: "auth",
		open: func(b *Browser) {
			b.cur().dialog = &dialogState{auth: &authDlg{req: engine.AuthRequest{AuthPrompt: netload.AuthPrompt{
				Origin: "http://example.com", Realm: "Test", Scheme: "Basic", Insecure: true, Failed: true}}}}
		},
		check: func(b *Browser, p *painter, f *fitReport) {
			l := b.authLayout(p, b.cur().dialog)
			user, pass := authFieldLabels()
			f.label(p, "username label", user, l.labelW-8)
			f.label(p, "password label", pass, l.labelW-8)
			ok, cancel := authButtonLabels()
			f.button(p, "sign in", ok, l.ok)
			f.button(p, "cancel", cancel, l.cancel)
			f.apart("buttons", l.ok, l.cancel)
			f.inside("sign in", l.ok, l.box)
			f.inside("cancel", l.cancel, l.box)
		},
		paint: func(b *Browser, p *painter) { b.paintAuthPanel(p) },
		close: func(b *Browser) { b.cur().dialog = nil },
	}
}

func fitPasskey(name string, req engine.PasskeyRequest) fitCase {
	return fitCase{
		name: "passkey-" + name,
		open: func(b *Browser) {
			b.cur().dialog = &dialogState{pk: &pkDlg{req: req}}
		},
		check: func(b *Browser, p *painter, f *fitReport) {
			l := b.pkLayout(p, b.cur().dialog)
			_, ok := pkTitle(req)
			f.button(p, "OK", ok, l.ok)
			f.inside("OK", l.ok, l.box)
			if !l.cancel.Empty() {
				f.button(p, "cancel", i18n.T("common.cancel", "Cancel"), l.cancel)
				f.inside("cancel", l.cancel, l.box)
				f.apart("buttons", l.ok, l.cancel)
			}
		},
		paint: func(b *Browser, p *painter) { b.paintPKPanel(p) },
		close: func(b *Browser) { b.cur().dialog = nil },
	}
}

func fitPassword(name string, kind pwBubbleKind, update bool) fitCase {
	return fitCase{
		name: "password-" + name,
		open: func(b *Browser) {
			bb := &pwBubble{kind: kind, tab: b.cur(), users: []string{"me"},
				offer: engine.PasswordOffer{Origin: "https://example.com", Username: "me", Password: "secret", Update: update}}
			if kind == pwBubbleSetup {
				bb.setupFields()
			}
			b.pw.bubble = bb
			b.pwLayout()
		},
		check: func(b *Browser, p *painter, f *fitReport) {
			bb := b.pw.bubble
			if kind == pwBubbleOffer || kind == pwBubbleSetup {
				l1, l2 := bb.fieldLabels()
				ur, pr := bb.rows()
				a1, a2 := ur.Min.X-8-(bb.rect.Min.X+16), pr.Min.X-8-(bb.rect.Min.X+16)
				if bb.stack {
					a1, a2 = bb.rect.W()-32, bb.rect.W()-32
				}
				f.label(p, "first label", l1, a1)
				f.label(p, "second label", l2, a2)
			}
			lb, rb := bb.buttons()
			ll, rl := bb.labels()
			f.button(p, "left", ll, lb)
			f.button(p, "right", rl, rb)
			f.apart("buttons", lb, rb)
			f.inside("left", lb, bb.rect)
			f.inside("right", rb, bb.rect)
		},
		paint: func(b *Browser, p *painter) { b.paintPwBubble(p) },
		close: func(b *Browser) { b.pw.bubble = nil },
	}
}

func fitBookmark(dialog bool) fitCase {
	name := "bookmark-bubble"
	if dialog {
		name = "bookmark-dialog"
	}
	return fitCase{
		name: name,
		open: func(b *Browser) {
			bm := b.bookmarks()
			if bm == nil {
				return
			}
			x, err := bm.Add("https://example.com/", "Example")
			if err != nil {
				return
			}
			b.openEditor(x.ID, !dialog, dialog)
		},
		check: func(b *Browser, p *painter, f *fitReport) {
			e := b.fx.edit
			if e == nil {
				f.out = append(f.out, "no bookmark editor")
				return
			}
			nr, _, _ := e.rows()
			for _, s := range e.fieldLabels() {
				f.label(p, "label", s, nr.Min.X-8-(e.rect.Min.X+16))
			}
			lb, rb := e.buttons()
			f.button(p, "left", e.leftLabel(), lb)
			f.button(p, "right", e.rightLabel(), rb)
			f.apart("buttons", lb, rb)
			f.inside("left", lb, e.rect)
			f.inside("right", rb, e.rect)
		},
		paint: func(b *Browser, p *painter) { b.paintBookmarkEditor(p) },
		close: func(b *Browser) {
			if e := b.fx.edit; e != nil {
				b.fx.edit = nil
				if bm := b.bookmarks(); bm != nil {
					bm.Remove(e.id)
				}
			}
		},
	}
}

func fitPicker(name string, sel engine.PickInfo, zap bool) fitCase {
	return fitCase{
		name: "picker-" + name,
		open: func(b *Browser) {
			b.epick = epickUI{on: true, t: b.cur(), url: b.cur().url, sel: sel, zap: zap, choice: 0}
		},
		check: func(b *Browser, p *painter, f *fitReport) {
			pk := &b.epick
			for i, c := range pk.ctl {
				f.inside(c.id, c.r, pk.panel)
				for _, d := range pk.ctl[i+1:] {
					if !strings.HasPrefix(c.id, "row:") && !strings.HasPrefix(d.id, "row:") {
						f.apart(c.id+"/"+d.id, c.r, d.r)
					}
				}
			}
		},
		paint: func(b *Browser, p *painter) { b.paintEPickPanel(p, float64(b.ch)/b.scale) },
		close: func(b *Browser) { b.epick = epickUI{} },
	}
}

func fitPrint(name string, printer bool) fitCase {
	return fitCase{
		name: "print-" + name,
		open: func(b *Browser) {
			t := b.cur()
			b.openPrint(t, false)
			pp := t.print
			if pp == nil || !printer {
				return
			}
			pp.dests = append(pp.dests[:1], PrintDestination{ID: "p", Name: "Printer", Duplex: true, Color: true, Collate: true,
				NumberUp: []int{2}, Qualities: []string{"draft", "high"}, Sources: []string{"Tray 1"}})
			b.selectPrintDest(t, pp, 1)
			pp.copies.set("2")
			pp.twoSided, pp.more = true, true
			pp.opts.Margins = int(engine.MarginsCustom)
			pp.pagesMode = pagesCustom
			pp.opts.ScalePct = 90
		},
		check: func(b *Browser, p *painter, f *fitReport) {
			pp := b.cur().print
			if pp == nil {
				f.out = append(f.out, "no print preview")
				return
			}
			l := b.printLayout(pp)
			// across only: a printer with every option is taller than
			// the window in any language (the panel does not scroll)
			side := l.side
			side.Max.Y = 1e6
			for i, c := range l.ctls {
				if c.label != "" {
					f.label(p, c.id+" label", c.label, c.lr.W())
					f.inside(c.id+" label", c.lr, side)
					f.apart(c.id+" label/control", c.lr, c.r)
				}
				f.inside(c.id, c.r, side)
				switch c.kind {
				case ctlCheck:
					f.label(p, c.id, c.opts[0], c.r.W()-22)
				case ctlButton:
					f.button(p, c.id, c.opts[0], c.r)
				}
				for _, d := range l.ctls[i+1:] {
					f.apart(c.id+"/"+d.id, c.r, d.r)
				}
			}
		},
		paint: func(b *Browser, p *painter) {
			pp := b.cur().print
			if pp == nil {
				return
			}
			b.paintPrint(image.Rect(0, 0, b.w, b.h))
		},
		close: func(b *Browser) {
			if t := b.cur(); t.print != nil {
				b.closePrint(t)
			}
		},
		onBuf: true,
	}
}

func fitAgent(name string, mk func() *agentPrompt) fitCase {
	var ap *agentPrompt
	return fitCase{
		name: "agent-" + name,
		open: func(b *Browser) { ap = mk() },
		check: func(b *Browser, p *painter, f *fitReport) {
			l := b.promptLayout(ap)
			deny, allow := l.ctrls[ap.denyIdx()], l.ctrls[ap.allowIdx()]
			f.button(p, "deny", i18n.T("agent_ui.deny", "Deny"), deny)
			f.button(p, "allow", ap.allowLabel(), allow)
			f.apart("buttons", deny, allow)
			f.inside("deny", deny, l.box)
			f.inside("allow", allow, l.box)
			f.label(p, "countdown", i18n.T("agent_ui.deny_countdown", "Denied automatically in {time}", "time", "1:00"), l.foot.W())
			f.apart("countdown/deny", l.foot, deny)
		},
		paint: func(b *Browser, p *painter) { b.paintPrompt(ap) },
		close: func(b *Browser) {},
		onBuf: true,
	}
}

// fitAssistLayout opens the assistant panel's layout for the mode
// controls (the mode button is placed where the configured panel has it).
func fitAssistLayout(b *Browser) assistLayout {
	b.assistFaces()
	b.as.open = true
	l := b.assistLayout(b.painter(nil))
	if l.mode.Empty() {
		l.mode = geom.RectXYWH(l.note.Max.X-70, l.note.Min.Y-1, 70, l.note.H()+2)
	}
	return l
}

func fitAssist(yolo bool) fitCase {
	name := "assistant-modes"
	if yolo {
		name = "assistant-yolo"
	}
	return fitCase{
		name: name,
		open: func(b *Browser) {
			b.as.md.menu = !yolo
			if yolo {
				b.as.md.dlg = &yoloDialog{}
			}
		},
		check: func(b *Browser, p *painter, f *fitReport) {
			l := fitAssistLayout(b)
			panel := geom.RectXYWH(0, 0, l.w, l.h)
			if !yolo {
				r, rows, _ := b.modeMenuLayout(l)
				f.inside("menu", r, panel)
				for i, row := range rows {
					f.inside(assistModes[i].id, row, r)
				}
				return
			}
			card, check, cancel, enable := b.yoloDialogRect(l)
			f.inside("card", card, panel)
			f.button(p, "enable", i18n.T("assistant_mode.yolo_enable", "Enable YOLO"), enable)
			f.button(p, "cancel", i18n.T("common.cancel", "Cancel"), cancel)
			f.inside("enable", enable, card)
			f.inside("cancel", cancel, card)
			f.apart("buttons", enable, cancel)
			f.apart("checkbox/enable", check, enable)
			tx := b.yoloTexts(p, card.W()-24)
			text := 12 + 26 + 18*float64(len(tx[0])-1) + 18*float64(len(tx[1])) + 16*float64(len(tx[2]))
			if card.Min.Y+text > check.Min.Y+0.5 {
				f.out = append(f.out, fmt.Sprintf("YOLO text ends at %.0f, under the checkbox at %.0f", card.Min.Y+text, check.Min.Y))
			}
		},
		paint: func(b *Browser, p *painter) {
			l := fitAssistLayout(b)
			p.rect(geom.RectXYWH(0, 0, l.w, l.h), colPopup)
			if yolo {
				b.paintYoloDialog(p, l)
			} else {
				b.paintAssistModeMenu(p, l)
			}
		},
		close: func(b *Browser) {
			b.as.open, b.as.md.menu, b.as.md.dlg = false, false, nil
		},
	}
}

// fitBars checks the infobars' buttons: they fit their labels and keep
// clear of the bar's icon (the message gives way: its shorter forms, or
// none, in a narrow window).
func fitBars() fitCase {
	return fitCase{
		name: "infobars",
		open: func(b *Browser) {},
		check: func(b *Browser, p *painter, f *fitReport) {
			r := geom.RectXYWH(0, 0, b.uiW(), sessionBarH)
			min := r.Min.X + 38 // the icon
			msg, always, once, _ := b.jsBarParts(p, r)
			if always.Min.X < min {
				f.out = append(f.out, fmt.Sprintf("JavaScript bar: buttons start at %.0f, message %.0f px", always.Min.X, msg.W()))
			}
			_ = once
			msg, allow, _, _ := b.gpuBarParts(p, r)
			if allow.Min.X < min {
				f.out = append(f.out, fmt.Sprintf("GPU bar: buttons start at %.0f, message %.0f px", allow.Min.X, msg.W()))
			}
			for _, k := range []sessionBarKind{sessionBarCrash, sessionBarOffer} {
				old := b.sbar
				b.sbar = &sessionBar{kind: k}
				btn, _ := b.sessionBarButtons(p)
				b.sbar = old
				sr := b.sessionBarRect()
				if btn.Min.X < sr.Min.X+38 {
					f.out = append(f.out, fmt.Sprintf("session bar: button starts at %.0f", btn.Min.X))
				}
			}
		},
		paint: func(b *Browser, p *painter) {},
		close: func(b *Browser) {},
	}
}

func fitCases() []fitCase {
	sel := engine.PickInfo{OK: true, Label: "div.ad", Filters: []string{"example.com##div.ad", "example.com##div"}, Up: true, Down: true,
		Modal: true, Unlock: []string{"example.com##html:style(overflow: auto !important)"}}
	return []fitCase{
		fitDialog("alert", false), fitDialog("confirm", true), fitDialog("prompt", false), fitDialog("beforeunload", false),
		fitAuth(),
		fitPasskey("create", engine.PasskeyRequest{Kind: engine.PasskeyCreate, RPID: "example.com", Origin: "https://example.com", UserName: "me"}),
		fitPasskey("get", engine.PasskeyRequest{Kind: engine.PasskeyGet, RPID: "example.com", Origin: "https://example.com",
			Accounts: []engine.PasskeyAccount{{ID: "1", Name: "me"}, {ID: "2", Name: "you"}}}),
		fitPasskey("unlock", engine.PasskeyRequest{Kind: engine.PasskeyUnlock, RPID: "example.com", Origin: "https://example.com", Password: true}),
		fitPassword("save", pwBubbleOffer, false), fitPassword("update", pwBubbleOffer, true), fitPassword("setup", pwBubbleSetup, false),
		fitPassword("consent", pwBubbleConsent, false), fitPassword("locked", pwBubbleLocked, false), fitPassword("manage", pwBubbleManage, false),
		fitBookmark(false), fitBookmark(true),
		fitPicker("hover", engine.PickInfo{}, false), fitPicker("picked", sel, false), fitPicker("zap", engine.PickInfo{}, true),
		fitPrint("pdf", false), fitPrint("printer", true),
		fitAgent("approve", func() *agentPrompt {
			p := newApprovePrompt("Claude Code", "1.0", "127.0.0.1", "/home/me/upload")
			p.deadline = time.Now().Add(time.Minute)
			return p
		}),
		fitAgent("elevate", func() *agentPrompt {
			return &agentPrompt{kind: promptElevate, client: "Claude Code", scope: agent.ScopeEval, why: "testing",
				deadline: time.Now().Add(time.Minute), hover: -1, press: -1, reply: make(chan agentAnswer, 1)}
		}),
		fitAssist(false), fitAssist(true),
		fitBars(),
	}
}

// TestI18nDialogsFit opens the chrome's dialogs, bubbles and panels with
// fixed designs (page dialogs, HTTP sign-in, passkeys, the password and
// bookmark bubbles, the element picker, print preview, the agent prompt,
// the assistant's mode menu and YOLO dialog, the infobars) at the
// default window size and at phone width, in every language: each label
// fits the control it is painted in (buttons and label columns grow,
// rows of buttons stack). The pseudo-locale is reported, not enforced.
// With UI_SHOT_DIR (or I18N_SHOT_DIR) set, each control is saved per
// language (fit-<control>-<lang>-<layout>.png).
func TestI18nDialogsFit(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })
	dir := shotDir()
	if dir == "" {
		dir = os.Getenv("I18N_SHOT_DIR")
	}
	layouts := []struct {
		name         string
		w, h         int
		scale        float64
		touch, phone bool
	}{
		{"desktop", 1280, 870, 1, false, false},
		{"phone", 800, 1600, 2, true, true},
	}
	defer func() { textElided = nil }()
	for _, lay := range layouts {
		h := startTouch(t, lay.w, lay.h, lay.scale, lay.touch, Config{})
		for _, l := range append(append([]i18n.Lang(nil), i18n.Languages...), i18n.Pseudo) {
			i18n.SetLanguage(l)
			for _, c := range fitCases() {
				var f fitReport
				var img *image.RGBA
				h.call(func() {
					b := h.b
					c.open(b)
					c.check(b, b.painter(nil), &f)
					scratch := image.NewRGBA(image.Rect(0, 0, b.w, b.h))
					draw.Draw(scratch, scratch.Rect, image.NewUniform(colToolbar), image.Point{}, draw.Src)
					textElided = func(s string, w, maxW float64) {
						f.out = append(f.out, fmt.Sprintf("painted elided: %q is %.0f px, %.0f px available", s, w, maxW))
					}
					c.paint(b, b.painter(scratch))
					textElided = nil
					if dir != "" {
						if c.onBuf && b.buf != nil {
							img = image.NewRGBA(b.buf.Rect)
							copy(img.Pix, b.buf.Pix)
						} else {
							img = scratch
						}
					}
					c.close(b)
					b.dirtyCh, b.dirtyPg = true, true
				})
				if img != nil && c.name != "infobars" {
					if fh, err := os.Create(filepath.Join(dir, fmt.Sprintf("fit-%s-%s-%s.png", c.name, l, lay.name))); err == nil {
						png.Encode(fh, img)
						fh.Close()
					}
				}
				for _, o := range f.out {
					if l == i18n.Pseudo {
						t.Logf("%s %s %s: %s", lay.name, l, c.name, o)
					} else {
						t.Errorf("%s %s %s: %s", lay.name, l, c.name, o)
					}
				}
			}
		}
		i18n.SetLanguage(i18n.English) // the harness quits at cleanup
	}
}
