//go:build darwin && !ios

package darwin

// NSDraggingDestination on the view: drags from Finder and other
// applications become ptypes.DragEvent (Enter, Over, Leave, Drop). The
// view accepts a copy whenever files, URLs or text are offered; the
// page decides what the drop does.

import "browser/platform/internal/ptypes"

// Pasteboard types (UTIs; the values of NSPasteboardTypeFileURL,
// NSPasteboardTypeURL and NSPasteboardTypeString).
const (
	utiFileURL = "public.file-url"
	utiURL     = "public.url"
	utiText    = "public.utf8-plain-text"
)

const (
	nsDragOperationNone = 0
	nsDragOperationCopy = 1
)

func dropViewMethods() []method {
	return []method{
		{"draggingEntered:", viewDragEntered, "Q@:@"},
		{"draggingUpdated:", viewDragUpdated, "Q@:@"},
		{"draggingExited:", viewDragExited, "v@:@"},
		{"prepareForDragOperation:", viewPrepareDrag, "B@:@"},
		{"performDragOperation:", viewPerformDrag, "B@:@"},
	}
}

// registerDragTypes makes the view a drop target (main thread).
func registerDragTypes(view uintptr) {
	withPool(func() {
		arr := msg(class("NSMutableArray"), "array")
		for _, t := range []string{utiFileURL, utiURL, utiText} {
			msg(arr, "addObject:", nsString(t))
		}
		msg(view, "registerForDraggedTypes:", arr)
	})
}

// dragOffer reports what the dragging pasteboard offers.
func dragOffer(info uintptr) (files, any bool) {
	pb := msg(info, "draggingPasteboard")
	if pb == 0 {
		return false, false
	}
	has := func(uti string) bool {
		arr := msg(class("NSArray"), "arrayWithObject:", nsString(uti))
		return msg(pb, "availableTypeFromArray:", arr) != 0
	}
	files = has(utiFileURL)
	return files, files || has(utiURL) || has(utiText)
}

// dragPoint is the drag position in device pixels of the view.
func (w *Window) dragPoint(info uintptr) (int, int) {
	loc := msgPoint(info, "draggingLocation")
	p := sendPoint(w.view, sel("convertPoint:fromView:"), loc, uintptr(0))
	w.mu.Lock()
	s := w.scale
	w.mu.Unlock()
	return PointToPx(p.X, p.Y, s)
}

func currentMods() ptypes.Mods {
	return ModsFromFlags(uint64(msg(class("NSEvent"), "modifierFlags")))
}

func (w *Window) dragEvent(kind ptypes.DragKind, info uintptr) uint64 {
	files, any := dragOffer(info)
	if !any {
		return nsDragOperationNone
	}
	x, y := w.dragPoint(info)
	w.q.push(ptypes.DragEvent{Kind: kind, X: x, Y: y, Mods: currentMods(), HasFiles: files})
	return nsDragOperationCopy
}

func viewDragEntered(self, cmd, info uintptr) uint64 {
	defer recoverCallback("draggingEntered:")
	w := windowFor(self)
	if w == nil || info == 0 {
		return nsDragOperationNone
	}
	var op uint64
	withPool(func() { op = w.dragEvent(ptypes.DragEnter, info) })
	return op
}

func viewDragUpdated(self, cmd, info uintptr) uint64 {
	defer recoverCallback("draggingUpdated:")
	w := windowFor(self)
	if w == nil || info == 0 {
		return nsDragOperationNone
	}
	var op uint64
	withPool(func() { op = w.dragEvent(ptypes.DragOver, info) })
	return op
}

func viewDragExited(self, cmd, info uintptr) {
	defer recoverCallback("draggingExited:")
	if w := windowFor(self); w != nil {
		w.q.push(ptypes.DragEvent{Kind: ptypes.DragLeave})
	}
}

func viewPrepareDrag(self, cmd, info uintptr) bool {
	defer recoverCallback("prepareForDragOperation:")
	return windowFor(self) != nil
}

// viewPerformDrag reads the dropped file URLs, other URLs and text.
func viewPerformDrag(self, cmd, info uintptr) (ok bool) {
	defer recoverCallback("performDragOperation:")
	w := windowFor(self)
	if w == nil || info == 0 {
		return false
	}
	withPool(func() {
		pb := msg(info, "draggingPasteboard")
		if pb == 0 {
			return
		}
		files, _ := dragOffer(info)
		var urls []dropURL
		classes := msg(class("NSArray"), "arrayWithObject:", class("NSURL"))
		for _, u := range nsArray(msg(pb, "readObjectsForClasses:options:", classes, uintptr(0)), ptypes.MaxDragFiles+maxDropURIs) {
			if msgBool(u, "isFileURL") {
				urls = append(urls, dropURL{File: true, Path: goString(msg(u, "path"))})
			} else {
				urls = append(urls, dropURL{URL: goString(msg(u, "absoluteString"))})
			}
		}
		text := ""
		if s := msg(pb, "stringForType:", nsString(utiText)); s != 0 && msg(s, "length") <= maxDropTextBytes {
			text = goString(s)
		}
		x, y := w.dragPoint(info)
		e := dragEventFrom(ptypes.DragDrop, x, y, currentMods(), files, urls, text)
		if !e.HasFiles && len(e.URIs) == 0 && e.Text == "" {
			return
		}
		w.q.push(e)
		ok = true
	})
	if !ok {
		w.q.push(ptypes.DragEvent{Kind: ptypes.DragLeave})
	}
	return ok
}
