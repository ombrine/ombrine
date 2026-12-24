package webapi_test

import (
	"testing"

	"browser/webapi"
)

func TestDataTransferFiles(t *testing.T) {
	e := newEnv(t, `<input type=file id=f multiple>`)
	check(t, e,
		`var d = new DataTransfer(); var a = new File(['hello'], 'a.txt', {type: 'text/plain'}); d.items.add(a).kind + ':' + d.items.length + ':' + d.types.join()`, "file:1:Files",
		`d.setData('text/plain', 'x'); d.types.join() + ':' + d.items.length + ':' + d.items[1].kind + ':' + d.items[1].type`, "text/plain,Files:2:file:text/plain",
		`(d.files === d.files) + ':' + d.files.length + ':' + (d.files[0] === d.items[1].getAsFile()) + ':' + d.files[0].name`, "true:1:true:a.txt",
		`var f = document.getElementById('f'); f.files = d.files; f.files.length + ':' + f.files[0].name + ':' + f.value`, `1:a.txt:C:\fakepath\a.txt`,
		`d.items.add(new File(['b'], 'b.bin')); d.clearData(); d.files.length + ':' + d.types.join()`, "2:Files",
		`d.items.remove(1); d.files.length + ':' + d.files[0].name`, "1:a.txt",
		`d.items.clear(); d.files.length + ':' + d.types.length`, "0:0",
		`String(d.items.add(new Blob(['x'])))`, "null",
	)
	noErrors(t, e)
}

func TestDragDataFiles(t *testing.T) {
	d := webapi.NewDragData()
	d.SetHasFiles(true)
	if got := d.Types(); len(got) != 1 || got[0] != "Files" {
		t.Fatalf("types = %q", got)
	}
	d.SetFiles([]webapi.FormFile{{Name: "/tmp/x/notes.TXT", Type: "Text/Plain", Data: []byte("hi")}})
	fs := d.Files()
	if len(fs) != 1 || fs[0].Name != "notes.TXT" || fs[0].Type != "text/plain" || string(fs[0].Data) != "hi" || fs[0].LastModified == 0 {
		t.Fatalf("files = %+v", fs)
	}
}

func TestWebkitRelativePath(t *testing.T) {
	e := newEnv(t, `<input type=file id=f webkitdirectory>`)
	n := e.Doc.GetElementByID("f")
	if err := webapi.SetInputFiles(n, []webapi.FormFile{{Name: "a.txt", Data: []byte("a"), RelativePath: "dir/sub/a.txt"}}); err != nil {
		t.Fatal(err)
	}
	check(t, e, `document.getElementById('f').files[0].webkitRelativePath + ':' + new File([], 'x').webkitRelativePath + '.'`, "dir/sub/a.txt:.")
	noErrors(t, e)
}
