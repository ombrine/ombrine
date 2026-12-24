package webapi

// PermissionStatus "change" events (Permissions API) for the permissions
// the host decides at run time: camera, microphone and display-capture
// (the engine's capture permission store), as Chromium fires them after
// a prompt is answered, a decision is changed in the settings, or an
// "Allow this time" grant goes away.

// PermissionWatcher is an optional Host extension: fn runs on the event
// loop after a permission of the document may have changed; cancel stops
// the calls.
type PermissionWatcher interface {
	WatchPermissions(fn func()) (cancel func())
}

// maxWatchedPermStatus bounds the PermissionStatus objects of a document
// that receive change events (the oldest stop updating).
const maxWatchedPermStatus = 64

const permWatchKey = "webapi.permwatch"

type permWatchState struct {
	statuses []*permStatus
	cancel   func()
}

// watchedPermission reports whether name's state is followed with change
// events.
func watchedPermission(name string) bool {
	switch name {
	case "camera", "microphone", "display-capture":
		return true
	}
	return false
}

// watchPermStatus keeps st's state current and fires "change" on it.
func (w *Window) watchPermStatus(st *permStatus) {
	pw, ok := w.host.(PermissionWatcher)
	if !ok || w.doc == nil || !watchedPermission(st.name) {
		return
	}
	ws, _ := w.doc.Node.UserData(permWatchKey).(*permWatchState)
	if ws == nil {
		ws = &permWatchState{}
		w.doc.Node.SetUserData(permWatchKey, ws)
	}
	if len(ws.statuses) >= maxWatchedPermStatus {
		copy(ws.statuses, ws.statuses[1:])
		ws.statuses[len(ws.statuses)-1] = nil
		ws.statuses = ws.statuses[:len(ws.statuses)-1]
	}
	ws.statuses = append(ws.statuses, st)
	if ws.cancel == nil {
		ws.cancel = pw.WatchPermissions(func() { w.permissionsChanged(ws) })
	}
}

// permissionsChanged recomputes the watched states (event loop).
func (w *Window) permissionsChanged(ws *permWatchState) {
	if !w.fullyActive() {
		return
	}
	for _, st := range append([]*permStatus(nil), ws.statuses...) {
		ns := w.permissionState(st.name)
		if ns == st.state {
			continue
		}
		st.state = ns
		w.FireEvent(st, "change", false, false)
	}
}
