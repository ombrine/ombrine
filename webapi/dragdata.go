package webapi

import (
	"strings"
	"time"

	"browser/js"
)

// DragMode is the mode of a drag data store (HTML drag-and-drop): the
// DataTransfer of dragstart may change the data, that of drop may read
// it, all other drag events only see the types.
type DragMode uint8

const (
	DragReadWrite DragMode = iota
	DragReadOnly
	DragProtected
)

// DragData is the drag data store of a drag-and-drop operation run by the
// host (the engine): each drag event's DataTransfer reads and writes it,
// subject to the mode the host sets before dispatching.
type DragData struct {
	dt   dataTransfer
	objs map[*Window]js.Value
}

// NewDragData returns an empty drag data store (dropEffect "none",
// effectAllowed "uninitialized").
func NewDragData() *DragData {
	return &DragData{dt: dataTransfer{drop: "none", allowed: "uninitialized"}}
}

// SetMode sets the store's mode for the next event.
func (d *DragData) SetMode(m DragMode) { d.dt.mode = m }

// SetData stores data of a format (the host filling a selection drag).
func (d *DragData) SetData(format, v string) { d.dt.set(format, v) }

// Data returns the data of a format ("" if none).
func (d *DragData) Data(format string) string { return d.dt.data[normalizeDTFormat(format)] }

// Types returns the store's types attribute (the formats, then "Files"
// when it has or offers files).
func (d *DragData) Types() []string { return append([]string(nil), d.dt.typesList()...) }

// SetFiles sets the store's file items (a drag of files from another
// application). Script reads them only in read-only mode (drop): in
// protected mode it sees their number and types, not names or bytes.
// Names are reduced to their last path component and types normalized;
// at most MaxInputFiles are kept. The Data slices are kept, not copied.
func (d *DragData) SetFiles(files []FormFile) {
	bs := make([]*blobData, 0, min(len(files), maxDTFiles))
	for _, f := range files {
		if len(bs) >= maxDTFiles {
			break
		}
		name := f.Name
		if j := strings.LastIndexAny(name, `/\`); j >= 0 {
			name = name[j+1:]
		}
		lm := f.LastModified
		if lm == 0 {
			lm = float64(time.Now().UnixMilli())
		}
		bs = append(bs, &blobData{data: f.Data, typ: normalizeBlobType(f.Type), isFile: true, name: name, lastModified: lm})
	}
	d.dt.setFiles(bs)
}

// SetHasFiles marks the store as offering files whose list is not known
// yet (types then includes "Files").
func (d *DragData) SetHasFiles(on bool) { d.dt.hasFiles = on }

// Files returns the store's file items (names, types and data).
func (d *DragData) Files() []FormFile {
	out := make([]FormFile, len(d.dt.files))
	for i, b := range d.dt.files {
		out[i] = FormFile{Name: b.name, Type: b.typ, Data: b.data, LastModified: b.lastModified}
	}
	return out
}

// DropEffect and SetDropEffect access the current drag operation.
func (d *DragData) DropEffect() string     { return d.dt.drop }
func (d *DragData) SetDropEffect(s string) { d.dt.drop = s }

// EffectAllowed returns the operations the source allows.
func (d *DragData) EffectAllowed() string { return d.dt.allowed }

// SetEffectAllowed sets the allowed operations (host default for
// selection drags).
func (d *DragData) SetEffectAllowed(s string) { d.dt.allowed = s }

// dragDataTransfer returns w's DataTransfer object for the store.
func (w *Window) dragDataTransfer(d *DragData) js.Value {
	if v, ok := d.objs[w]; ok {
		return v
	}
	cl := w.classes["DataTransfer"]
	if cl == nil || w.rt == nil {
		return js.Null
	}
	v := w.rt.NewHostObject(cl.JS, &d.dt).Value()
	if d.objs == nil {
		d.objs = map[*Window]js.Value{}
	}
	if len(d.objs) < 16 {
		d.objs[w] = v
	}
	return v
}
