package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// uploadPart is a multipart part received by uploadServer.
type uploadPart struct{ name, filename, ctype, data string }

// uploadServer serves a multipart upload form at /form and records the
// parts POSTed to /up.
func uploadServer(t *testing.T) (srv *httptest.Server, got func() []uploadPart) {
	var mu sync.Mutex
	var parts []uploadPart
	done := false
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path != "/up" {
			io.WriteString(w, `<!doctype html><body style="margin:0"><form method=post action=/up enctype=multipart/form-data>
<input type=text name=t value=hi><input type=file id=f name=doc><input type=file id=g name=other>
<button id=go style="width:100px;height:40px">Send</button></form>`)
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("multipart reader: %v", err)
			return
		}
		var ps []uploadPart
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(p)
			ps = append(ps, uploadPart{p.FormName(), p.FileName(), p.Header.Get("Content-Type"), string(b)})
		}
		mu.Lock()
		parts, done = ps, true
		mu.Unlock()
		io.WriteString(w, `<!doctype html><p id=r>ok</p>`)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []uploadPart {
		deadline := time.Now().Add(testTimeout)
		for time.Now().Before(deadline) {
			mu.Lock()
			d, ps := done, parts
			mu.Unlock()
			if d {
				return ps
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the form was not submitted")
		return nil
	}
}

func checkUploadParts(t *testing.T, parts []uploadPart, data string) {
	t.Helper()
	want := []uploadPart{
		{"t", "", "", "hi"},
		{"doc", "notes.txt", "text/plain", data},
		{"other", "", "application/octet-stream", ""},
	}
	if len(parts) != len(want) {
		t.Fatalf("parts: %+v", parts)
	}
	for i := range want {
		if parts[i] != want[i] {
			t.Errorf("part %d = %+v, want %+v", i, parts[i], want[i])
		}
	}
}

// TestAgentSetFilesSubmit: files set by AgentSetFiles reach the server in
// a multipart/form-data submission (webapi's form submission), and
// new FormData(form) holds them.
func TestAgentSetFilesSubmit(t *testing.T) {
	srv, got := uploadServer(t)
	tp := newWebPage(t)
	tp.load(srv.URL + "/form")
	data := "binary\x00\xffdata\r\n--"
	f := agentByID(tp, "f")
	var err error
	tp.do(func(d *Doc) {
		err = d.AgentSetFiles(f, []AgentFile{{Name: "dir/notes.txt", Type: "text/plain", Data: []byte(data)}})
	})
	if err != nil {
		t.Fatal(err)
	}
	wantJS(t, tp, "(fd => [fd.get('doc').name, fd.get('doc').type, fd.get('doc').size, fd.get('other').name])(new FormData(document.forms[0]))",
		`["notes.txt","text/plain",16,""]`)
	tp.click("go")
	checkUploadParts(t, got(), data)
}

// TestAgentSetFilesSubmitNoJS: the same without scripting (the engine's
// own form submission).
func TestAgentSetFilesSubmitNoJS(t *testing.T) {
	srv, got := uploadServer(t)
	tp := newTestPage(t, false)
	tp.load(srv.URL + "/form")
	data := strings.Repeat("x", 1000)
	f := agentByID(tp, "f")
	var err error
	tp.do(func(d *Doc) {
		err = d.AgentSetFiles(f, []AgentFile{{Name: `C:\notes.txt`, Type: "text/plain", Data: []byte(data)}})
	})
	if err != nil {
		t.Fatal(err)
	}
	tp.click("go")
	checkUploadParts(t, got(), data)
}
