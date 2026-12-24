package engine

import (
	"bytes"
	"mime/multipart"
	"net/textproto"
	"strings"

	"browser/dom"
	"browser/netload"
	"browser/webapi"
)

// activation is dom's ActivationHook: activation behaviour that the dom
// package leaves to the engine (links, submit/reset buttons, labels).
func (ds *docState) activation(target *dom.Node, ev *dom.Event) {
	if ds.unloaded || target == nil {
		return
	}
	if ds.pdf != nil && ev.IsTrusted && ds.pdf.onClick(target) { // viewer toolbar (pdfview.go)
		return
	}
	if ds.rd.req != nil && ev.IsTrusted && ds.readerClick(target) { // reader view toolbar (reader.go)
		return
	}
	newTab := false
	if d, ok := ev.Detail.(*MouseDetail); ok {
		newTab = d.Ctrl || d.Meta || d.Button == 1
	} else if ev.IsTrusted {
		newTab = ds.in.mods.Ctrl()
	}
	if fa, ok := ds.win.(formActivator); ok && isFormButton(target) {
		// one form-submission implementation: webapi's (validation,
		// submit/formdata events, requestSubmit semantics, encodings)
		fa.FormActivation(target, ev)
		return
	}
	switch {
	case target.IsHTMLElement("a") || target.IsHTMLElement("area") || target.IsSVG() && target.LocalName == "a":
		if d, ok := ev.Detail.(*MouseDetail); ok && ev.IsTrusted && d.Alt && !d.Ctrl && !d.Meta && d.Button == 0 {
			// Alt+click saves the link target (downloads.go)
			if href := linkHref(target); href != "" && ds.linkDownload(target, href, "", true) {
				return
			}
		}
		ds.followLink(target, newTab)
	case target.IsHTMLElement("input"):
		switch target.InputType() {
		case "submit", "image":
			if f := target.FormOwner(); f != nil {
				ds.submitForm(f, target, false)
			}
		case "reset":
			if f := target.FormOwner(); f != nil {
				ds.resetForm(f)
			}
		case "file":
			ds.openFileChooser(target, false) // filechooser.go
		}
	case target.IsHTMLElement("button"):
		t := strings.ToLower(strings.TrimSpace(target.GetAttr("type")))
		switch t {
		case "", "submit":
			if f := target.FormOwner(); f != nil && !target.IsDisabled() {
				ds.submitForm(f, target, false)
			}
		case "reset":
			if f := target.FormOwner(); f != nil {
				ds.resetForm(f)
			}
		}
	case target.IsHTMLElement("label"):
		ds.activateLabel(target, ev)
	}
}

// formActivator is implemented by script windows that implement form
// submission (webapi). The engine's own submission code below is used
// when scripting is disabled.
type formActivator interface {
	FormActivation(target *dom.Node, ev *dom.Event)
	ImplicitSubmission(field *dom.Node)
}

// isFormButton reports whether n is a submit or reset button.
func isFormButton(n *dom.Node) bool {
	if isSubmitButton(n) {
		return true
	}
	if n.IsHTMLElement("input") && n.InputType() == "reset" {
		return true
	}
	return n.IsHTMLElement("button") && strings.EqualFold(strings.TrimSpace(n.GetAttr("type")), "reset")
}

func linkHref(n *dom.Node) string {
	if n.IsSVG() {
		h, ok := n.GetAttribute("href")
		if !ok {
			h, _ = n.GetAttributeNS("http://www.w3.org/1999/xlink", "href")
		}
		if u, err := netload.Resolve(n.OwnerDocument.BaseURL(), strings.TrimSpace(h)); err == nil {
			return u.String()
		}
		return ""
	}
	if u := n.ResolveURLAttr("href"); u != "" {
		return u
	}
	return ""
}

// followLink navigates to a hyperlink's target.
func (ds *docState) followLink(n *dom.Node, newTab bool) {
	href := linkHref(n)
	if href == "" {
		return
	}
	if name, ok := downloadAttr(n); ok && ds.linkDownload(n, href, name, false) {
		return // downloads.go
	}
	// the link's target (frame name, _parent, _top, ...) selects the
	// browsing context; the navigation carries this document as its
	// initiator (javascript: URLs are authorized against the target)
	target, _ := n.GetAttribute("target")
	if newTab {
		target = "_blank"
	}
	ds.navigateNamed(target, navRequest{url: href, refPolicy: elemRefPolicy(n)}) // referrerpolicy, rel=noreferrer (referrer.go)
}

func labelable(n *dom.Node) bool {
	if n.Type != dom.ElementNode || !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "button", "meter", "output", "progress", "select", "textarea":
		return true
	case "input":
		return n.InputType() != "hidden"
	}
	return false
}

func (ds *docState) activateLabel(label *dom.Node, ev *dom.Event) {
	var control *dom.Node
	if f, ok := label.GetAttribute("for"); ok {
		if c := ds.doc.GetElementByID(f); c != nil && labelable(c) {
			control = c
		}
	} else {
		label.Walk(func(n *dom.Node) bool {
			if control != nil {
				return false
			}
			if n != label && labelable(n) {
				control = n
				return false
			}
			return true
		})
	}
	if control == nil || control.IsDisabled() {
		return
	}
	// clicks on interactive content inside the label do not activate it
	if t, ok := ev.Target.(*dom.Node); ok && t != nil {
		for n := t; n != nil && n != label; n = n.Parent {
			if n == control || n.IsHTMLElement("a") || n.IsHTMLElement("button") || n.IsHTMLElement("input") ||
				n.IsHTMLElement("select") || n.IsHTMLElement("textarea") {
				return
			}
		}
	}
	if control.IsFocusable() {
		ds.focus(control, false)
	}
	if isButtonLike(control) {
		d := ds.mouseDetail(0, ptZero)
		ds.click(control, d)
		return
	}
	// every other control gets the synthetic click too (HTML: "run
	// synthetic click activation steps on the labeled control"; Chromium
	// dispatches it after focusing): pages open their pickers and search
	// sheets from a click listener on a text input inside a label
	// (booking.com's readonly destination field). Only the event: a
	// <select> keeps its popup closed, as in Chromium.
	ds.labelClick(label, control, ev.IsTrusted)
}

// labelClick dispatches the synthetic click of a label's activation on
// its non-button control (untrusted when the label's click was).
func (ds *docState) labelClick(label, control *dom.Node, trusted bool) {
	const busy = "engine.labelClick"
	if label.UserData(busy) != nil || ds.unloaded || !control.IsConnected() {
		return // a click listener re-entering the label's activation
	}
	label.SetUserData(busy, true)
	defer label.SetUserData(busy, nil)
	if !trusted {
		if c, ok := ds.win.(interface{ Click(*dom.Node, bool) }); ok {
			c.Click(control, false)
		}
		return
	}
	d := ds.mouseDetail(0, ptZero)
	d.Detail = 0
	ds.dispatch(control, mouseEvent("click", true, true, d, "PointerEvent"))
}

func (ds *docState) resetForm(form *dom.Node) {
	ev := dom.NewEvent("reset", true, true)
	if !ds.dispatch(form, ev) {
		return
	}
	for _, el := range form.FormElements() {
		el.ResetFormControl()
	}
	if ds.in.editNode != nil {
		ds.syncEdit(ds.in.editNode)
	}
	ds.p.dirty = true
}

// implicitSubmit handles Enter in a single-line text field.
func (ds *docState) implicitSubmit(field *dom.Node) {
	if ds.pdf != nil && ds.pdf.onEnter(field) { // viewer page/zoom boxes (pdfview.go)
		return
	}
	if fa, ok := ds.win.(formActivator); ok {
		fa.ImplicitSubmission(field)
		return
	}
	form := field.FormOwner()
	if form == nil {
		return
	}
	var def *dom.Node
	blocking := 0
	for _, el := range form.FormElements() {
		if def == nil && isSubmitButton(el) {
			def = el
		}
		if el.IsHTMLElement("input") {
			switch el.InputType() {
			case "text", "search", "url", "tel", "email", "password", "date", "month", "week", "time",
				"datetime-local", "number":
				blocking++
			}
		}
	}
	if def != nil {
		if !def.IsDisabled() {
			ds.syntheticClick(def)
		}
		return
	}
	if blocking > 1 {
		return
	}
	ds.submitForm(form, nil, false)
}

func isSubmitButton(n *dom.Node) bool {
	if n.IsHTMLElement("button") {
		t := strings.ToLower(strings.TrimSpace(n.GetAttr("type")))
		return t == "" || t == "submit"
	}
	if n.IsHTMLElement("input") {
		t := n.InputType()
		return t == "submit" || t == "image"
	}
	return false
}

// formEntry is an entry of a form's entry list; file entries (from
// <input type=file>) have file set and value = the file's name.
type formEntry struct {
	name, value string
	file        *webapi.FormFile
}

// formData constructs the entry list of form.
func formData(form, submitter *dom.Node) []formEntry {
	var out []formEntry
	for _, el := range form.FormElements() {
		if el.IsDisabled() {
			continue
		}
		if isSubmitButton(el) || el.IsHTMLElement("button") || el.IsHTMLElement("input") && (el.InputType() == "button" || el.InputType() == "reset") {
			if el != submitter {
				continue
			}
		}
		name := el.GetAttr("name")
		if el.IsHTMLElement("input") && el.InputType() == "image" {
			pre := ""
			if name != "" {
				pre = name + "."
			}
			out = append(out, formEntry{name: pre + "x", value: "0"}, formEntry{name: pre + "y", value: "0"})
			continue
		}
		if name == "" {
			continue
		}
		switch {
		case el.IsHTMLElement("select"):
			for _, o := range el.SelectedOptions() {
				if o.IsDisabled() {
					continue
				}
				out = append(out, formEntry{name: name, value: o.Value()})
			}
		case el.IsHTMLElement("textarea"):
			v := strings.ReplaceAll(strings.ReplaceAll(el.Value(), "\r\n", "\n"), "\n", "\r\n")
			out = append(out, formEntry{name: name, value: v})
		case el.IsHTMLElement("input"):
			switch el.InputType() {
			case "checkbox", "radio":
				if !el.Checked() {
					continue
				}
				v, ok := el.GetAttribute("value")
				if !ok {
					v = "on"
				}
				out = append(out, formEntry{name: name, value: v})
			case "file":
				// the selection (webapi.SetInputFiles), or one empty file
				files := webapi.InputFiles(el)
				if len(files) == 0 {
					out = append(out, formEntry{name: name, file: &webapi.FormFile{Type: "application/octet-stream"}})
				}
				for i := range files {
					f := files[i]
					out = append(out, formEntry{name: name, value: f.Name, file: &f})
				}
			default:
				if name == "_charset_" && el.InputType() == "hidden" {
					out = append(out, formEntry{name: name, value: "UTF-8"})
					continue
				}
				out = append(out, formEntry{name: name, value: el.Value()})
			}
		case el.IsHTMLElement("button"):
			out = append(out, formEntry{name: name, value: el.GetAttr("value")})
		}
	}
	return out
}

func urlencode(entries []formEntry, enc string) string {
	var b strings.Builder
	for i, e := range entries {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(netload.PercentEncodeAfterEncoding(enc, strings.ReplaceAll(e.name, "\r\n", "\n"), formURLEncodedByte, true))
		b.WriteByte('=')
		b.WriteString(netload.PercentEncodeAfterEncoding(enc, e.value, formURLEncodedByte, true))
	}
	return b.String()
}

// formURLEncodedByte reports whether c is in the
// application/x-www-form-urlencoded percent-encode set.
func formURLEncodedByte(c byte) bool {
	return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '*' || c == '-' || c == '.' || c == '_')
}

// submitForm implements form submission (GET query, urlencoded / multipart
// / text/plain POST) for documents without scripting (with scripting the
// webapi form bindings submit). fromScript skips the submit event.
func (ds *docState) submitForm(form, submitter *dom.Node, fromScript bool) {
	if ds.unloaded || form == nil {
		return
	}
	if ds.formSubmissionSandboxed(form) { // sandbox without allow-forms (sandbox_forms.go)
		return
	}
	attr := func(formAttr, attr string) string {
		if submitter != nil {
			if v, ok := submitter.GetAttribute(formAttr); ok {
				return v
			}
		}
		return form.GetAttr(attr)
	}
	novalidate := form.HasAttribute("novalidate") || submitter != nil && submitter.HasAttribute("formnovalidate")
	if !fromScript {
		if !novalidate {
			for _, el := range form.FormElements() {
				if el.HasAttribute("required") && !el.IsDisabled() && (isTextControl(el) || el.IsHTMLElement("select")) && el.Value() == "" ||
					el.HasAttribute("required") && el.IsHTMLElement("input") && el.InputType() == "checkbox" && !el.Checked() {
					inv := dom.NewEvent("invalid", false, true)
					if ds.dispatch(el, inv) {
						ds.focus(el, true)
					}
					return
				}
			}
		}
		ev := dom.NewEvent("submit", true, true)
		ev.Interface = "SubmitEvent"
		if submitter != nil {
			ev.Detail = submitter
		}
		if !ds.dispatch(form, ev) || !ds.current() {
			return
		}
	}
	if ds.ipage != nil && ds.ipageSubmit(form, submitter) { // internal page channel (internalchannel.go)
		return
	}
	ds.afPageNavigated() // password manager (autofill.go)
	action := strings.TrimSpace(attr("formaction", "action"))
	base := ds.baseURL()
	enc := netload.OutputEncoding(ds.doc.CharacterSet) // accept-charset is not consulted here
	target, err := netload.ResolveEncoding(base, action, enc)
	if action == "" || err != nil {
		target = ds.url
	}
	method := strings.ToLower(strings.TrimSpace(attr("formmethod", "method")))
	enctype := strings.ToLower(strings.TrimSpace(attr("formenctype", "enctype")))
	tgt := strings.TrimSpace(attr("formtarget", "target"))
	entries := formData(form, submitter)
	req := navRequest{initiator: ds.url, formSubmit: true}
	switch method {
	case "dialog":
		return
	case "post":
		req.method = "POST"
		switch enctype {
		case "multipart/form-data":
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			for _, e := range entries {
				h := textproto.MIMEHeader{}
				if e.file != nil {
					h.Set("Content-Disposition", `form-data; name="`+escapeQuotes(e.name)+`"; filename="`+escapeQuotes(string(netload.EncodeHTML(enc, e.file.Name)))+`"`)
					ct := e.file.Type // normalized by webapi.SetInputFiles
					if ct == "" {
						ct = "application/octet-stream"
					}
					h.Set("Content-Type", ct)
					w, _ := mw.CreatePart(h)
					w.Write(e.file.Data)
					continue
				}
				h.Set("Content-Disposition", `form-data; name="`+escapeQuotes(e.name)+`"`)
				w, _ := mw.CreatePart(h)
				w.Write(netload.EncodeHTML(enc, e.value))
			}
			mw.Close()
			req.body = buf.Bytes()
			req.contentType = mw.FormDataContentType()
		case "text/plain":
			var b strings.Builder
			for _, e := range entries {
				b.WriteString(e.name + "=" + e.value + "\r\n")
			}
			req.body = netload.EncodeHTML(enc, b.String())
			req.contentType = "text/plain"
		default:
			req.body = []byte(urlencode(entries, enc))
			req.contentType = "application/x-www-form-urlencoded"
		}
		req.url = target.String()
	default:
		if target.Scheme == "javascript" {
			req.url = target.String()
			break
		}
		u := *target
		u.RawQuery = urlencode(entries, enc)
		u.ForceQuery = true
		u.Fragment, u.RawFragment = "", ""
		req.url = u.String()
	}
	if !ds.formActionURLAllowed(req.url) { // CSP form-action (sandbox_forms.go)
		return
	}
	ds.navigateNamed(tgt, req)
}

func escapeQuotes(s string) string {
	return strings.NewReplacer(`"`, "%22", "\r", "%0D", "\n", "%0A").Replace(s)
}
