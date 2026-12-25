package webapi

// FormData, the form entry list construction algorithm and the form
// submission encoders (urlencoded, multipart/form-data, text/plain).

import (
	"bytes"
	"crypto/rand"
	"io"
	"mime"
	"mime/multipart"
	"strings"

	"browser/dom"
	"browser/js"
	"browser/netload"
)

// FormFile is the file of a form entry.
type FormFile struct {
	Name         string
	Type         string // MIME type ("" = unknown)
	Data         []byte
	LastModified float64 // ms since epoch
	// RelativePath is File.webkitRelativePath (files of a folder chosen
	// for <input type=file webkitdirectory>), "" otherwise.
	RelativePath string
}

// FormEntry is one entry of a form's entry list (HTML "entry list"): a
// name with either a string value or a file.
type FormEntry struct {
	Name  string
	Value string    // the value of string entries
	File  *FormFile // non-nil for file entries
}

// fdEntry is a FormData entry: a string value or a File object.
type fdEntry struct {
	name  string
	value string
	file  *js.Object // File object (host *blobData) or nil
}

// formData is the host of FormData objects.
type formData struct {
	list []fdEntry
}

func (fd *formData) entries() []FormEntry {
	out := make([]FormEntry, len(fd.list))
	for i, e := range fd.list {
		out[i] = FormEntry{Name: e.name, Value: e.value}
		if e.file != nil {
			if b, ok := blobOf(e.file.Value()); ok {
				out[i].File = &FormFile{Name: b.name, Type: b.typ, Data: b.data, LastModified: b.lastModified}
			}
		}
	}
	return out
}

// isSubmitButton reports whether n is a submit button.
func isSubmitButton(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode {
		return false
	}
	if n.IsHTMLElement("button") {
		t, ok := n.GetAttribute("type")
		t = strings.ToLower(t)
		return !ok || t == "submit" || (t != "reset" && t != "button")
	}
	if n.IsHTMLElement("input") {
		t := n.InputType()
		return t == "submit" || t == "image"
	}
	return false
}

func hasDatalistAncestor(n *dom.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.IsHTMLElement("datalist") {
			return true
		}
	}
	return false
}

// FormEntryList implements the HTML "constructing the entry list"
// algorithm for form with the given submitter (nil for none). A file
// input contributes its selected files (SetInputFiles), or one empty file
// entry when none is selected. The formdata event is not fired.
func (w *Window) FormEntryList(form, submitter *dom.Node) []FormEntry {
	var out []FormEntry
	if form == nil {
		return nil
	}
	for _, f := range form.FormElements() {
		if f.Type != dom.ElementNode || !f.IsHTML() {
			continue
		}
		isInput := f.LocalName == "input"
		switch f.LocalName {
		case "input", "button", "select", "textarea":
		default:
			if f.IsFormAssociatedCustom() && !f.IsDisabled() {
				out = append(out, w.faceEntries(f)...)
			}
			continue // not submittable (fieldset, output, object, ...)
		}
		if hasDatalistAncestor(f) || f.IsDisabled() {
			continue
		}
		typ := ""
		if isInput {
			typ = f.InputType()
		}
		if (f.LocalName == "button" || (isInput && (typ == "submit" || typ == "reset" || typ == "button" || typ == "image"))) && f != submitter {
			continue
		}
		if isInput && (typ == "checkbox" || typ == "radio") && !f.Checked() {
			continue
		}
		if isInput && typ == "image" {
			name := ""
			if n, ok := f.GetAttribute("name"); ok && n != "" {
				name = n + "."
			}
			// The selected coordinate is not tracked; (0, 0) is used.
			out = append(out, FormEntry{Name: name + "x", Value: "0"}, FormEntry{Name: name + "y", Value: "0"})
			continue
		}
		name, ok := f.GetAttribute("name")
		if !ok || name == "" {
			continue
		}
		switch {
		case f.LocalName == "select":
			for _, o := range f.Options() {
				if o.Selected() && !o.IsDisabled() {
					out = append(out, FormEntry{Name: name, Value: o.Value()})
				}
			}
		case isInput && (typ == "checkbox" || typ == "radio"):
			v, ok := f.GetAttribute("value")
			if !ok {
				v = "on"
			}
			out = append(out, FormEntry{Name: name, Value: v})
		case isInput && typ == "file":
			out = appendFileEntries(out, name, f)
		case isInput && typ == "hidden" && strings.EqualFold(name, "_charset_"):
			out = append(out, FormEntry{Name: name, Value: "UTF-8"})
		default:
			out = append(out, FormEntry{Name: name, Value: f.Value()})
		}
		if dn, ok := f.GetAttribute("dirname"); ok && dn != "" {
			if f.LocalName == "textarea" || (isInput && (typ == "text" || typ == "search" || typ == "tel" || typ == "url" || typ == "email" || typ == "password" || typ == "submit" || typ == "reset" || typ == "button" || typ == "hidden")) {
				dir := "ltr"
				if d, ok := f.GetAttribute("dir"); ok && strings.EqualFold(d, "rtl") {
					dir = "rtl"
				}
				out = append(out, FormEntry{Name: dn, Value: dir})
			}
		}
	}
	return out
}

// normalizeNewlines converts lone CR and LF to CRLF.
func normalizeNewlines(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

// formPairs converts an entry list to name/value pairs ("converting an
// entry list to a list of name-value pairs"): files become their names,
// newlines are normalized to CRLF.
func formPairs(entries []FormEntry) []kvPair {
	out := make([]kvPair, len(entries))
	for i, e := range entries {
		v := e.Value
		if e.File != nil {
			v = e.File.Name
		} else {
			v = normalizeNewlines(v)
		}
		out[i] = kvPair{normalizeNewlines(e.Name), v}
	}
	return out
}

// EncodeFormURLEncoded serializes an entry list as
// application/x-www-form-urlencoded (UTF-8), as for form submission.
func EncodeFormURLEncoded(entries []FormEntry) string {
	return serializeURLEncoded(formPairs(entries))
}

// EncodeFormURLEncodedWith is EncodeFormURLEncoded with the form's
// encoding (a canonical output encoding name): names and values are
// "percent-encoded after encoding", so a character the encoding cannot
// represent becomes "%26%23N%3B" ("&#N;").
func EncodeFormURLEncodedWith(entries []FormEntry, charset string) string {
	if netload.OutputEncoding(charset) == "UTF-8" {
		return EncodeFormURLEncoded(entries)
	}
	inSet := func(c byte) bool { return inFormSet(rune(c)) }
	var b strings.Builder
	for i, kv := range formPairs(entries) {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(netload.PercentEncodeAfterEncoding(charset, kv.name, inSet, true))
		b.WriteByte('=')
		b.WriteString(netload.PercentEncodeAfterEncoding(charset, kv.value, inSet, true))
	}
	return b.String()
}

// EncodeTextPlain serializes an entry list as text/plain form data
// ("name=value\r\n" per entry).
func EncodeTextPlain(entries []FormEntry) string {
	var b strings.Builder
	for _, kv := range formPairs(entries) {
		b.WriteString(kv.name)
		b.WriteByte('=')
		b.WriteString(kv.value)
		b.WriteString("\r\n")
	}
	return b.String()
}

// EncodeTextPlainWith is EncodeTextPlain encoded with the form's encoding
// (unencodable characters become "&#N;").
func EncodeTextPlainWith(entries []FormEntry, charset string) []byte {
	return netload.EncodeHTML(charset, EncodeTextPlain(entries))
}

func multipartEscape(s string) string {
	return strings.NewReplacer("\n", "%0A", "\r", "%0D", `"`, "%22").Replace(s)
}

// EncodeMultipart serializes an entry list as multipart/form-data. It
// returns the body and the Content-Type header value (with boundary).
func EncodeMultipart(entries []FormEntry) (body []byte, contentType string) {
	return EncodeMultipartWith(entries, "UTF-8")
}

// multipartBoundary returns a boundary in Chromium's format
// ("----WebKitFormBoundary" and 16 random alphanumerics), so the request
// body does not single out this browser.
func multipartBoundary() string {
	const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789AB" // 64, as Chromium's table
	var rb [16]byte
	_, _ = rand.Read(rb[:])
	b := []byte("----WebKitFormBoundary")
	for _, r := range rb {
		b = append(b, alnum[r&63])
	}
	return string(b)
}

// EncodeMultipartWith is EncodeMultipart with the form's encoding: field
// names, file names and values are encoded with it (unencodable characters
// become "&#N;"); file contents are sent as is.
func EncodeMultipartWith(entries []FormEntry, charset string) (body []byte, contentType string) {
	body, contentType, _ = encodeMultipartChecked(entries, charset)
	return body, contentType
}

// encodeMultipartChecked serializes entries as multipart/form-data bounded by
// MaxBlobSize. Oversized entries are not started, so the returned body is
// always well-formed multipart even when err is non-nil.
func encodeMultipartChecked(entries []FormEntry, charset string) (body []byte, contentType string, err error) {
	enc := func(s string) []byte { return netload.EncodeHTML(charset, s) }
	boundary := multipartBoundary()
	closingLen := len(boundary) + 6 // "--" + boundary + "--\r\n"
	var b bytes.Buffer
	for _, e := range entries {
		rem := MaxBlobSize - b.Len() - closingLen
		if rem <= 0 || len(e.Name) > rem {
			err = RangeErr("FormData body exceeds maximum size")
			break
		}
		if e.File != nil {
			if len(e.File.Name) > rem || len(e.File.Type) > rem || len(e.File.Data) > rem {
				err = RangeErr("FormData body exceeds maximum size")
				break
			}
		} else if len(e.Value) > rem {
			err = RangeErr("FormData body exceeds maximum size")
			break
		}
		name := enc(multipartEscape(normalizeNewlines(e.Name)))
		var hdr bytes.Buffer
		hdr.WriteString("--" + boundary + "\r\n")
		hdr.WriteString(`Content-Disposition: form-data; name="`)
		hdr.Write(name)
		var payload []byte
		if e.File != nil {
			hdr.WriteString(`"; filename="`)
			hdr.Write(enc(multipartEscape(e.File.Name)))
			hdr.WriteString("\"\r\n")
			t := e.File.Type
			if t == "" {
				t = "application/octet-stream"
			}
			hdr.WriteString("Content-Type: " + t + "\r\n\r\n")
			payload = e.File.Data
		} else {
			hdr.WriteString("\"\r\n\r\n")
			payload = enc(normalizeNewlines(e.Value))
		}
		if hdr.Len()+len(payload)+2 > rem {
			err = RangeErr("FormData body exceeds maximum size")
			break
		}
		b.Write(hdr.Bytes())
		b.Write(payload)
		b.WriteString("\r\n")
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.Bytes(), "multipart/form-data; boundary=" + boundary, err
}

// parseFormBody parses a urlencoded or multipart body (Body.formData()).
func parseFormBody(body []byte, contentType string) ([]FormEntry, error) {
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, TypeErr("Failed to fetch: invalid MIME type")
	}
	switch mt {
	case "application/x-www-form-urlencoded":
		var out []FormEntry
		for _, kv := range parseURLEncoded(string(body)) {
			out = append(out, FormEntry{Name: kv.name, Value: kv.value})
		}
		return out, nil
	case "multipart/form-data":
		bd := params["boundary"]
		if bd == "" {
			return nil, TypeErr("Invalid multipart boundary")
		}
		r := multipart.NewReader(bytes.NewReader(body), bd)
		var out []FormEntry
		for i := 0; i < maxParamPairs; i++ {
			p, err := r.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, TypeErr("Failed to parse multipart body")
			}
			data, err := io.ReadAll(io.LimitReader(p, MaxBlobSize))
			if err != nil {
				return nil, TypeErr("Failed to parse multipart body")
			}
			name := p.FormName()
			if fn := p.FileName(); fn != "" || strings.Contains(p.Header.Get("Content-Disposition"), "filename=") {
				t := p.Header.Get("Content-Type")
				if t == "" {
					t = "text/plain"
				}
				out = append(out, FormEntry{Name: name, File: &FormFile{Name: fn, Type: t, Data: data}})
			} else {
				out = append(out, FormEntry{Name: name, Value: decodeUTF8BOM(data)})
			}
		}
		return out, nil
	}
	return nil, TypeErr("Failed to execute 'formData': Invalid MIME type")
}

// newFormDataFrom creates a FormData object from Go entries.
func (w *Window) newFormDataFrom(entries []FormEntry) js.Value {
	fd := &formData{}
	for _, e := range entries {
		fd.list = append(fd.list, w.fdEntryFrom(e))
	}
	return w.rt.NewHostObject(w.classes["FormData"].JS, fd).Value()
}

func (w *Window) fdEntryFrom(e FormEntry) fdEntry {
	if e.File == nil {
		return fdEntry{name: e.Name, value: e.Value}
	}
	b := &blobData{data: e.File.Data, typ: normalizeBlobType(e.File.Type), isFile: true, name: e.File.Name, lastModified: e.File.LastModified}
	if b.lastModified == 0 {
		b.lastModified = float64(w.host.Now().UnixMilli())
	}
	return fdEntry{name: e.Name, file: w.newBlob(b).Object()}
}

func (w *Window) installFormData() {
	fdc := w.DefineClass("FormData", "", func(c *Call) js.Value {
		fd := &formData{}
		if c.Has(0) {
			form := w.nodeOf(c.Arg(0))
			if form == nil || !form.IsHTMLElement("form") {
				c.TypeError("Failed to construct 'FormData': parameter 1 is not of type 'HTMLFormElement'.")
			}
			var sub *dom.Node
			if c.Has(1) && !c.Arg(1).IsNull() {
				sub = w.nodeOf(c.Arg(1))
				if sub == nil || sub.Type != dom.ElementNode {
					c.TypeError("Failed to construct 'FormData': parameter 2 is not of type 'HTMLElement'.")
				}
				if !isSubmitButton(sub) {
					c.TypeError("Failed to construct 'FormData': The specified element is not a submit button.")
				}
				if sub.FormOwner() != form {
					c.DOMError("NotFoundError", "Failed to construct 'FormData': The specified element is not owned by this form element.")
				}
			}
			// The forms bindings construct the entry list with sanitized
			// control values and fire the formdata event.
			entries, ok := w.formsEntryList(form, sub, "UTF-8")
			if !ok {
				c.DOMError("InvalidStateError", "Failed to construct 'FormData': The form is already constructing its entry list.")
			}
			for _, e := range entries {
				fd.list = append(fd.list, w.fdEntryFrom(e))
			}
		}
		c.This.Object().SetHost(fd)
		return js.Undefined
	}, 0)
	fh := func(c *Call) *formData { return HostAs[*formData](c) }
	// makeEntry implements "create an entry".
	makeEntry := func(c *Call) fdEntry {
		name := c.Str(0)
		v := c.Arg(1)
		if b, ok := blobOf(v); ok {
			if !b.isFile || c.Has(2) {
				fname := "blob"
				if b.isFile {
					fname = b.name
				}
				if c.Has(2) {
					fname = c.Str(2)
				}
				lm := b.lastModified
				if !b.isFile || c.Has(2) {
					lm = float64(w.host.Now().UnixMilli())
				}
				nb := &blobData{data: b.data, typ: b.typ, isFile: true, name: fname, lastModified: lm}
				return fdEntry{name: name, file: w.newBlob(nb).Object()}
			}
			return fdEntry{name: name, file: v.Object()}
		}
		if c.Has(2) {
			c.TypeError("parameter 2 is not of type 'Blob'.")
		}
		return fdEntry{name: name, value: w.toStr(v)}
	}
	entryValue := func(e fdEntry) js.Value {
		if e.file != nil {
			return e.file.Value()
		}
		return Str(e.value)
	}
	fdc.Method("append", 2, func(c *Call) js.Value {
		c.Need(2)
		fd := fh(c)
		if len(fd.list) >= maxParamPairs {
			c.RangeError("too many entries")
		}
		fd.list = append(fd.list, makeEntry(c))
		return js.Undefined
	})
	fdc.Method("set", 2, func(c *Call) js.Value {
		c.Need(2)
		fd := fh(c)
		e := makeEntry(c)
		found := false
		out := fd.list[:0]
		for _, x := range fd.list {
			if x.name == e.name {
				if found {
					continue
				}
				found = true
				x = e
			}
			out = append(out, x)
		}
		clear(fd.list[len(out):]) // removed entries hold File objects
		fd.list = out
		if !found {
			fd.list = append(fd.list, e)
		}
		return js.Undefined
	})
	fdc.Method("delete", 1, func(c *Call) js.Value {
		c.Need(1)
		fd := fh(c)
		name := c.Str(0)
		out := fd.list[:0]
		for _, x := range fd.list {
			if x.name != name {
				out = append(out, x)
			}
		}
		clear(fd.list[len(out):])
		fd.list = out
		return js.Undefined
	})
	fdc.Method("get", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		for _, x := range fh(c).list {
			if x.name == name {
				return entryValue(x)
			}
		}
		return js.Null
	})
	fdc.Method("getAll", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		var vals []js.Value
		for _, x := range fh(c).list {
			if x.name == name {
				vals = append(vals, entryValue(x))
			}
		}
		return w.NewArray(vals...)
	})
	fdc.Method("has", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		for _, x := range fh(c).list {
			if x.name == name {
				return Bool(true)
			}
		}
		return Bool(false)
	})
	fdc.Method("forEach", 1, func(c *Call) js.Value {
		fd := fh(c)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("parameter 1 is not of type 'Function'.")
		}
		for i := 0; i < len(fd.list); i++ {
			x := fd.list[i]
			c.Call(fn, c.Arg(1), entryValue(x), Str(x.name), c.This)
		}
		return js.Undefined
	})
	mk := func(kind int) Fn {
		return func(c *Call) js.Value {
			l := fh(c).list
			vals := make([]js.Value, len(l))
			for i, x := range l {
				vals[i] = w.NewArray(Str(x.name), entryValue(x))
			}
			return c.Call(w.helper("makeIterator"), js.Undefined, w.NewArray(vals...), Int(kind))
		}
	}
	fdc.Method("entries", 0, mk(2))
	fdc.Method("keys", 0, mk(0))
	fdc.Method("values", 0, mk(1))
	fdc.Iterable("entries")
}
