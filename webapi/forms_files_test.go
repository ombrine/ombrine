package webapi_test

import (
	"strings"
	"testing"

	"browser/dom"
	"browser/layout"
	"browser/webapi"
	"browser/webapi/webapitest"
)

func TestFormsSetInputFiles(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f method=post action="/p" enctype="multipart/form-data">
<input type=file id=doc name=doc required><input type=file id=many name=many multiple><input type=file id=other name=other>
<input name=t value=x></form>`)
	doc := e.W.NodeOf(e.Eval(`doc`))
	many := e.W.NodeOf(e.Eval(`many`))
	if err := webapi.SetInputFiles(e.W.NodeOf(e.Eval(`f`)), nil); err == nil {
		t.Error("SetInputFiles on a form succeeded")
	}
	e.Expect(`doc.validity.valueMissing`, "true")
	e.Run(`var old = doc.files`)
	if err := webapi.SetInputFiles(doc, []webapi.FormFile{{Name: `C:\dir/report.txt`, Type: "Text/Plain", Data: []byte("hello, world!\n")}}); err != nil {
		t.Fatal(err)
	}
	if err := webapi.SetInputFiles(many, []webapi.FormFile{{Name: "a.bin", Data: []byte{1, 2, 3}}, {Name: "b.png", Type: "image/png", Data: []byte("PNG")}}); err != nil {
		t.Fatal(err)
	}
	e.Expect(`[doc.files.length, doc.files[0].name, doc.files[0].type, doc.files[0].size, doc.value, doc.files === doc.files, old === doc.files, old.length].join()`,
		`1,report.txt,text/plain,14,C:\fakepath\report.txt,true,false,0`)
	e.Expect(`doc.validity.valueMissing`, "false")
	e.Expect(`doc.files[0].lastModified > 0`, "true")

	// new FormData(form)
	e.Run(`var fd = new FormData(f), d = fd.get('doc'), m = fd.getAll('many'), o = fd.get('other')`)
	e.Expect(`[d instanceof File, d.name, d.type, d.size].join()`, "true,report.txt,text/plain,14")
	e.Expect(`m.map(x => x.name + ':' + x.type + ':' + x.size).join()`, "a.bin::3,b.png:image/png:3")
	e.Expect(`[o instanceof File, o.name, o.type, o.size].join()`, "true,,application/octet-stream,0")

	// FormEntryList from Go
	got := e.W.FormEntryList(e.W.NodeOf(e.Eval(`f`)), nil)
	if len(got) != 5 || got[0].File == nil || got[0].File.Name != "report.txt" || string(got[0].File.Data) != "hello, world!\n" ||
		got[3].File == nil || got[3].File.Name != "" || got[4].Value != "x" {
		t.Errorf("FormEntryList: %+v", got)
	}

	// form submission (multipart/form-data), in a fresh document whose
	// window has a submitting host
	e2 := webapitest.New(t, `<!doctype html>`+strings.TrimPrefix(e.String(`f.outerHTML`), "<!doctype html>"))
	h := &formsSubmitHost{Host: e2.Host}
	w := webapi.NewWindow(h, webapi.Options{})
	webapi.SetInputFiles(e2.Doc.GetElementByID("doc"), webapi.InputFiles(doc))
	webapi.SetInputFiles(e2.Doc.GetElementByID("many"), webapi.InputFiles(many))
	if _, err := w.Eval(`document.getElementById('f').submit(); 0`); err != nil {
		t.Fatal(err)
	}
	e2.RunTasks()
	if len(h.subs) != 1 {
		t.Fatalf("submissions: %d", len(h.subs))
	}
	body := string(h.subs[0].Body)
	for _, want := range []string{
		`name="doc"; filename="report.txt"` + "\r\nContent-Type: text/plain\r\n\r\nhello, world!\n\r\n",
		`name="many"; filename="a.bin"` + "\r\nContent-Type: application/octet-stream\r\n\r\n\x01\x02\x03\r\n",
		`name="many"; filename="b.png"` + "\r\nContent-Type: image/png\r\n\r\nPNG\r\n",
		`name="other"; filename=""` + "\r\nContent-Type: application/octet-stream\r\n\r\n\r\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("multipart body lacks %q:\n%q", want, body)
		}
	}

	// the files setter moves a FileList; value = "" and reset clear
	e.Run(`other.files = many.files`)
	e.Expect(`[other.files === many.files, other.value, new FormData(f).getAll('other').length].join()`, `true,C:\fakepath\a.bin,2`)
	e.Expect(`doc.value = ''; [doc.files.length, doc.value, doc.validity.valueMissing, new FormData(f).get('doc').name].join()`, "0,,true,")
	e.Expect(`doc.files.length`, "0")
	e.Expect(`(function(){ try { doc.value = 'x' } catch (err) { return err.name } })()`, "InvalidStateError")
	e.Expect(`f.reset(); [many.files.length, other.files.length, many.value].join()`, "0,0,")
	if len(webapi.InputFiles(many)) != 0 {
		t.Error("reset kept the Go-side selection")
	}
	formsNoErrors(t, e)
}

func TestFormsSetInputFilesNoWindow(t *testing.T) {
	// The Go-side store and its limits.
	e := webapitest.New(t, `<!doctype html><input type=file id=x>`)
	n := e.Doc.GetElementByID("x")
	if err := webapi.SetInputFiles(n, make([]webapi.FormFile, webapi.MaxInputFiles+1)); err == nil {
		t.Error("too many files accepted")
	}
	if err := webapi.SetInputFiles(n, []webapi.FormFile{{Name: "a", Type: "bad\r\ntype", Data: []byte("1")}}); err != nil {
		t.Fatal(err)
	}
	if f := webapi.InputFiles(n); len(f) != 1 || f[0].Name != "a" || f[0].Type != "" {
		t.Errorf("InputFiles: %+v", f)
	}
	n.SetAttribute("type", "text")
	if f := webapi.InputFiles(n); f != nil {
		t.Errorf("InputFiles of a text input: %+v", f)
	}
}

// TestFormsFileLabel: a selection sets the label layout draws (the file's
// name, or the count) and bumps the document version; clearing removes it.
func TestFormsFileLabel(t *testing.T) {
	e := formsEnv(t, `<!doctype html><input type=file id=one><input type=file id=many multiple>`)
	one := e.W.NodeOf(e.Eval(`one`))
	many := e.W.NodeOf(e.Eval(`many`))
	label := func(n *dom.Node) string { s, _ := n.UserData(layout.FileLabelKey).(string); return s }
	v := one.OwnerDocument.Version
	if err := webapi.SetInputFiles(one, []webapi.FormFile{{Name: "dir/notes.txt", Data: []byte("x")}}); err != nil {
		t.Fatal(err)
	}
	if got := label(one); got != "notes.txt" {
		t.Errorf("label %q, want notes.txt", got)
	}
	if one.OwnerDocument.Version == v {
		t.Error("selection did not bump the document version")
	}
	webapi.SetInputFiles(many, []webapi.FormFile{{Name: "a"}, {Name: "b"}, {Name: "c"}})
	if got := label(many); got != "3 files" {
		t.Errorf("label %q, want 3 files", got)
	}
	e.Run(`one.value = ''`)
	if got := label(one); got != "" {
		t.Errorf("label after value='' %q", got)
	}
	webapi.SetInputFiles(many, nil)
	if got := label(many); got != "" {
		t.Errorf("label after clearing %q", got)
	}
}
