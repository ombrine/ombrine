package webapi

import "browser/js"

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

// Types returns the formats in the store.
func (d *DragData) Types() []string { return append([]string(nil), d.dt.formats...) }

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
