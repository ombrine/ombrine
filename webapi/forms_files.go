package webapi

// Selected files of <input type=file>: a Go-side store on the element
// (SetInputFiles, InputFiles) read by the files getter (FileList of File
// objects, built per window and cached under fkFiles), the "filename"
// value mode (C:\fakepath\name), constraint validation (valueMissing) and
// the form entry lists (FormData, form submission). The store needs no
// Window, so the engine's script-less form submission reads it too.

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"browser/dom"
	"browser/js"
	"browser/layout"
)

// fkFileData is the user-data key of an input's selected files
// (*inputFiles).
const fkFileData = "webapi.forms.filedata"

// FileChooserHost is implemented by hosts that can show a file chooser
// for a file input: input.showPicker() calls ShowFileChooser when the
// window has transient activation; the host consumes it and reports
// whether a chooser was requested.
type FileChooserHost interface {
	ShowFileChooser(n *dom.Node) bool
}

// MaxInputFiles bounds the files of one <input type=file>.
const MaxInputFiles = 1000

type inputFiles struct{ files []FormFile }

// SetInputFiles sets the selected files of <input type=file> n, as a
// user's file selection would (an empty list clears it). Names are reduced
// to their last path component; types are normalized like Blob types
// (lowercase, "" when not printable ASCII); a zero LastModified becomes
// now. The Data slices are kept, not copied: callers must not modify them
// afterwards. Script sees a new FileList in input.files and value becomes
// C:\fakepath\<first name>. No events are fired. It needs no Window, so it
// works on documents without scripting. Errors: not a file input, more
// than MaxInputFiles files, or more than MaxBlobSize bytes in total.
func SetInputFiles(n *dom.Node, files []FormFile) error {
	if n == nil || !n.IsHTMLElement("input") || n.InputType() != "file" {
		return errors.New("not a file input")
	}
	if len(files) > MaxInputFiles {
		return errors.New("too many files")
	}
	total := 0
	for _, f := range files {
		total += len(f.Data)
		if total > MaxBlobSize {
			return errors.New("files too large")
		}
	}
	n.SetUserData(fkFiles, nil) // the cached FileList is stale
	if len(files) == 0 {
		clearInputFiles(n)
		return nil
	}
	now := float64(time.Now().UnixMilli())
	out := make([]FormFile, len(files))
	for i, f := range files {
		name := f.Name
		if j := strings.LastIndexAny(name, `/\`); j >= 0 {
			name = name[j+1:]
		}
		f.Name = name
		f.Type = normalizeBlobType(f.Type)
		if len(f.RelativePath) > 4096 {
			f.RelativePath = ""
		}
		if f.LastModified == 0 {
			f.LastModified = now
		}
		out[i] = f
	}
	n.SetUserData(fkFileData, &inputFiles{files: out})
	setFileLabel(n, fileLabel(out))
	return nil
}

// fileLabel is what a file input shows for a selection: the file's name,
// or the count, as in Blink.
func fileLabel(files []FormFile) string {
	switch len(files) {
	case 0:
		return ""
	case 1:
		if files[0].Name != "" {
			return files[0].Name
		}
	}
	return strconv.Itoa(len(files)) + " files"
}

// setFileLabel stores the label layout draws for n (layout.FileLabelKey)
// and invalidates the layout when it changes.
func setFileLabel(n *dom.Node, label string) {
	old, _ := n.UserData(layout.FileLabelKey).(string)
	if old == label {
		return
	}
	if label == "" {
		n.SetUserData(layout.FileLabelKey, nil)
	} else {
		n.SetUserData(layout.FileLabelKey, label)
	}
	n.OwnerDocument.BumpVersion()
}

// InputFiles returns the selected files of <input type=file> n (nil when
// none are selected or n is not a file input). The result must not be
// modified.
func InputFiles(n *dom.Node) []FormFile {
	if n == nil || !n.IsHTMLElement("input") || n.InputType() != "file" {
		return nil
	}
	if f, ok := n.UserData(fkFileData).(*inputFiles); ok {
		return f.files
	}
	return nil
}

// clearInputFiles drops n's selected files (value = "", form reset).
func clearInputFiles(n *dom.Node) {
	n.SetUserData(fkFiles, nil)
	n.SetUserData(fkFileData, nil)
	setFileLabel(n, "")
}

// inputFileValue is the value of a file input: C:\fakepath\ and the first
// selected file's name, or "".
func inputFileValue(n *dom.Node) string {
	if f := InputFiles(n); len(f) > 0 {
		return `C:\fakepath\` + f[0].Name
	}
	return n.Value()
}

// appendFileEntries appends the entries of file input n named name: one
// per selected file, or one empty file entry (no name,
// application/octet-stream) when none is selected.
func appendFileEntries(out []FormEntry, name string, n *dom.Node) []FormEntry {
	files := InputFiles(n)
	if len(files) == 0 {
		return append(out, FormEntry{Name: name, File: &FormFile{Type: "application/octet-stream"}})
	}
	for i := range files {
		f := files[i]
		out = append(out, FormEntry{Name: name, File: &f})
	}
	return out
}

// inputFileList returns the FileList of n's selected files in w (cached
// until the selection changes).
func (w *Window) inputFileList(n *dom.Node) js.Value {
	return w.cachedObject(n, fkFiles, func() js.Value {
		files := InputFiles(n)
		vals := make([]js.Value, 0, len(files))
		for _, f := range files {
			vals = append(vals, w.newBlob(&blobData{data: f.Data, typ: f.Type, isFile: true, name: f.Name, lastModified: f.LastModified, relPath: f.RelativePath}))
		}
		return w.formsNewFileList(vals)
	})
}

// setInputFileList implements the files setter: fl's File objects become
// n's selection and fl its FileList.
func (w *Window) setInputFileList(n *dom.Node, o *js.Object, fl *formsFileList) {
	files := make([]FormFile, 0, len(fl.files))
	for _, v := range fl.files {
		if b, ok := blobOf(v); ok {
			files = append(files, FormFile{Name: b.name, Type: b.typ, Data: b.data, LastModified: b.lastModified, RelativePath: b.relPath})
		}
	}
	if len(files) == 0 {
		n.SetUserData(fkFileData, nil)
	} else {
		n.SetUserData(fkFileData, &inputFiles{files: files})
	}
	n.SetUserData(fkFiles, &nodeWrapper{w: w, obj: o})
}
