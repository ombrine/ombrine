package engine

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform"
)

// chooserRec records the file chooser requests of a test page.
type chooserRec struct {
	mu   sync.Mutex
	reqs []FileChooserRequest
}

func (c *chooserRec) add(r FileChooserRequest) {
	c.mu.Lock()
	c.reqs = append(c.reqs, r)
	c.mu.Unlock()
}

func (c *chooserRec) n() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.reqs) }

func (c *chooserRec) wait(t *testing.T, n int) FileChooserRequest {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		if len(c.reqs) >= n {
			r := c.reqs[n-1]
			c.mu.Unlock()
			return r
		}
		c.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no file chooser request #%d", n)
	return FileChooserRequest{}
}

func loadChooserPage(t *testing.T, body string) (*testPage, *chooserRec) {
	t.Helper()
	rec := &chooserRec{}
	s := newServer(t, map[string]string{"/p": `<!doctype html><html><head><style>html,body{margin:0}body{font:16px/20px sans-serif}</style>
<script>window.L=[];function log(s){L.push(String(s))}</script></head><body>` + body + `</body></html>`})
	tp := newWebPage(t, func(c *Config) { c.OnChooseFiles = rec.add })
	tp.load(s.URL + "/p")
	tp.SendInput(platform.FocusEvent{Focused: true})
	return tp, rec
}

const chooserInputs = `<input type=file id=f multiple accept=".PDF, image/*,text/plain,bogus" style="position:absolute;left:0;top:0;width:200px;height:30px">
<input type=file id=d webkitdirectory style="position:absolute;left:0;top:100px;width:200px;height:30px">
<label id=lab for=f style="position:absolute;left:0;top:200px;width:100px;height:30px">label</label>
<button id=b style="position:absolute;left:300px;top:0;width:100px;height:30px">pick</button>
<script>["input","change","cancel"].forEach(function(t){document.addEventListener(t,function(e){log(t+":"+e.target.id+":"+e.isTrusted)})});
b.addEventListener("click",function(){f.showPicker()});</script>`

func TestFileChooserClick(t *testing.T) {
	tp, rec := loadChooserPage(t, chooserInputs)
	// script without a user gesture: nothing
	tp.Eval(`f.click();try{f.showPicker()}catch(e){log(e.name)}`)
	tp.idle()
	wantJS(t, tp, "L.join()", `"NotAllowedError"`)
	if rec.n() != 0 {
		t.Fatalf("chooser opened without user activation")
	}
	tp.clickAt(50, 15)
	r := rec.wait(t, 1)
	if !r.Multiple || r.Directory || !reflect.DeepEqual(r.Accept, []string{".pdf", "image/*", "text/plain"}) {
		t.Errorf("request = %+v", r)
	}
	// one chooser at a time
	tp.clickAt(50, 115)
	tp.idle()
	if rec.n() != 1 {
		t.Fatalf("second chooser while one is open")
	}
	wantJS(t, tp, "f.files.length", `0`)
	r.Reply([]ChosenFile{{Name: "a.txt", Type: "text/plain", Data: []byte("hello")}, {Name: "b.pdf", Data: []byte("%PDF")}})
	r.Reply(nil) // ignored
	wantJSSoon(t, tp, "L.join()", `"NotAllowedError,input:f:true,change:f:true"`)
	wantJS(t, tp, "[f.files.length,f.files[0].name,f.files[0].type,f.files[1].name,f.value]", `[2,"a.txt","text/plain","b.pdf","C:\\fakepath\\a.txt"]`)
	tp.do(func(*Doc) {})
	// the directory input
	tp.clickAt(50, 115)
	r = rec.wait(t, 2)
	if !r.Directory || r.Multiple {
		t.Errorf("directory request = %+v", r)
	}
	r.Reply(nil) // cancelled
	wantJSSoon(t, tp, "L.slice(3).join()", `"cancel:d:true"`)
	// a label activates its file input
	tp.clickAt(20, 215)
	r = rec.wait(t, 3)
	r.Reply([]ChosenFile{{Name: "c.png", Type: "image/png", Data: []byte{1}}})
	wantJSSoon(t, tp, "[f.files.length,f.files[0].name]", `[1,"c.png"]`)
	// showPicker in a click handler (user activation)
	tp.clickAt(350, 15)
	r = rec.wait(t, 4)
	r.Reply([]ChosenFile{{Name: "x", RelativePath: "dir/x", Data: []byte("1")}, {Name: "y", Data: []byte("2")}})
	wantJSSoon(t, tp, "[f.files.length,f.files[0].webkitRelativePath]", `[2,"dir/x"]`)
}

func TestFileChooserDisabledAndRemoved(t *testing.T) {
	tp, rec := loadChooserPage(t, `<input type=file id=f disabled style="position:absolute;left:0;top:0;width:200px;height:30px">
<input type=file id=g style="position:absolute;left:0;top:100px;width:200px;height:30px">`)
	tp.clickAt(50, 15)
	tp.idle()
	if rec.n() != 0 {
		t.Fatal("disabled input opened a chooser")
	}
	tp.clickAt(50, 115)
	r := rec.wait(t, 1)
	tp.Eval("window.G=g;g.remove()")
	tp.idle()
	r.Reply([]ChosenFile{{Name: "a", Data: []byte("x")}})
	wantJS(t, tp, "G.files.length", `0`)
	// the chooser is free again
	tp.Eval(`document.body.appendChild(G)`)
	tp.idle()
	tp.clickAt(50, 115)
	rec.wait(t, 2)
}

func TestLoadChosenFiles(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "top", "sub"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "top", "a.txt"), []byte("A"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "top", "sub", "b.html"), []byte("<b>"), 0o644))
	_ = os.Symlink(filepath.Join(dir, "top"), filepath.Join(dir, "top", "sub", "loop"))
	fs, err := LoadChosenFiles([]string{filepath.Join(dir, "top", "a.txt"), "relative", filepath.Join(dir, "top")}, false)
	if err != nil || len(fs) != 1 || fs[0].Name != "a.txt" || string(fs[0].Data) != "A" || !strings.HasPrefix(fs[0].Type, "text/plain") || fs[0].RelativePath != "" {
		t.Fatalf("files = %+v, %v", fs, err)
	}
	fs, err = LoadChosenFiles([]string{filepath.Join(dir, "top")}, true)
	if err != nil || len(fs) != 2 {
		t.Fatalf("folder = %+v, %v", fs, err)
	}
	if fs[0].RelativePath != "top/a.txt" || fs[1].RelativePath != "top/sub/b.html" || fs[1].Type != "text/html" {
		t.Errorf("folder files = %+v", fs)
	}
	if _, err := LoadChosenFiles([]string{filepath.Join(dir, "missing")}, false); err == nil {
		t.Error("missing file: no error")
	}
}

// wantJSSoon is wantJS for results that arrive asynchronously.
func wantJSSoon(t *testing.T, tp *testPage, expr, want string) {
	t.Helper()
	got := ""
	for deadline := time.Now().Add(testTimeout); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got = evalJS(tp, expr); got == want {
			return
		}
	}
	t.Errorf("%s = %s, want %s", expr, got, want)
}

func TestParseAccept(t *testing.T) {
	got := parseAccept(" .Jpg ,image/*, audio/* ,application/pdf,*/*,text/*,., .a/b, x ,video/*")
	want := []string{".jpg", "image/*", "audio/*", "application/pdf", "video/*"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseAccept = %q, want %q", got, want)
	}
}

func TestExternalDragFiles(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(p1, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	tp, _ := loadChooserPage(t, `<div id=z style="position:absolute;left:0;top:0;width:200px;height:100px"></div>
<input type=file id=f style="position:absolute;left:0;top:200px;width:200px;height:30px">
<div id=n style="position:absolute;left:300px;top:0;width:100px;height:100px"></div>
<script>["dragenter","dragleave","drop"].forEach(function(t){document.addEventListener(t,function(e){var d=e.dataTransfer;
log(t+":"+e.target.id+":"+d.types.join("+")+":"+d.files.length+":"+d.items.length+":"+(d.items[0]&&d.items[0].kind))})});
z.addEventListener("dragover",function(e){e.preventDefault()});
z.addEventListener("drop",function(e){e.preventDefault();var f=e.dataTransfer.files[0];log("file:"+f.name+":"+f.size+":"+(e.dataTransfer.items[0].getAsFile()===f));
f.text().then(function(s){log("text:"+s)})});
document.addEventListener("change",function(e){log("change:"+e.target.id)});</script>`)
	drag := func(kind platform.DragKind, x, y int, files []string) {
		tp.ExternalDrag(platform.DragEvent{Kind: kind, X: x, Y: y, HasFiles: true, Files: files})
		tp.do(func(*Doc) {})
	}
	drag(platform.DragEnter, 50, 50, []string{p1})
	drag(platform.DragOver, 60, 50, nil)
	drag(platform.DragDrop, 60, 50, nil)
	wantJSSoon(t, tp, "L.join()", `"dragenter:z:Files:0:1:file,file:notes.txt:5:true,text:hello,drop:z:Files:1:1:file"`)
	// a drop on a file input sets its files; files arriving only at the drop (XDND)
	tp.Eval("L.length=0")
	tp.idle()
	tp.ExternalDrag(platform.DragEvent{Kind: platform.DragEnter, X: 50, Y: 210, HasFiles: true})
	tp.do(func(*Doc) {})
	drag(platform.DragDrop, 50, 212, []string{p1})
	wantJSSoon(t, tp, "[f.files.length, f.files.length&&f.files[0].name]", `[1,"notes.txt"]`)
	wantJS(t, tp, "L.join()", `"dragenter:f:Files:0:0:undefined,drop:f:Files:1:1:file,change:f"`)
	// not accepted elsewhere: dragleave, no drop; leaving fires dragleave
	tp.Eval("L.length=0")
	tp.idle()
	drag(platform.DragEnter, 350, 50, []string{p1})
	drag(platform.DragDrop, 350, 50, nil)
	drag(platform.DragEnter, 50, 50, []string{p1})
	drag(platform.DragLeave, 0, 0, nil)
	wantJSSoon(t, tp, "L.join()", `"dragenter:n:Files:0:1:file,dragleave:n:Files:0:1:file,dragenter:z:Files:0:1:file,dragleave:z:Files:0:1:file"`)
}

func TestExternalDragText(t *testing.T) {
	tp, _ := loadChooserPage(t, `<input id=t style="position:absolute;left:0;top:0;width:200px;height:24px">`)
	tp.ExternalDrag(platform.DragEvent{Kind: platform.DragEnter, X: 20, Y: 10})
	tp.ExternalDrag(platform.DragEvent{Kind: platform.DragDrop, X: 20, Y: 10, Text: "dropped"})
	tp.do(func(*Doc) {})
	wantJSSoon(t, tp, "t.value", `"dropped"`)
}
