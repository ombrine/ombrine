package xdgportal

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"browser/internal/i18n"
	"browser/platform/internal/dbus"
	"browser/platform/internal/ptypes"
	"browser/platform/internal/urilist"
)

// FileChooser portal (org.freedesktop.portal.FileChooser): the desktop's
// own open/save dialogs, also from sandboxes. OpenFile and SaveFile
// answer through a Request object's Response signal with the chosen
// file:// URIs. Missing portals, failed calls and malformed answers are
// ptypes.ErrNoFileDialog (callers then show their own dialog); a dialog
// the user cancelled gives no paths and no error.

const fileChooserIf = "org.freedesktop.portal.FileChooser"

// Limits on what we send and accept.
const (
	maxChooserFilters  = 32
	maxChooserPatterns = 64 // per filter
	maxChooserText     = 1024
	// FileChooserCallTimeout bounds the calls before the dialog shows
	// (subscription, the method call itself, the version property). The
	// wait for the user's answer is not bounded.
	FileChooserCallTimeout = 5 * time.Second
)

func noDialog(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ptypes.ErrNoFileDialog}, a...)...)
}

// OpenFile shows the portal's open dialog. parent is the parent window
// identifier ("x11:<hex>", "wayland:<handle>" or ""). It returns the
// chosen absolute paths (at most ptypes.MaxDragFiles), nil and nil when
// the user cancelled. ctx bounds the whole exchange, including the
// user's answer; closing conn ends it too.
func OpenFile(ctx context.Context, conn *dbus.Conn, parent string, o ptypes.OpenFileOptions) ([]string, error) {
	version := fileChooserVersion(ctx, conn)
	if o.Directory && version != 0 && version < 3 {
		return nil, noDialog("portal FileChooser version %d cannot choose folders", version)
	}
	title := o.Title
	if title == "" {
		switch {
		case o.Directory:
			title = "Select Folder"
		case o.Multiple:
			title = "Open Files"
		default:
			title = "Open File"
		}
	}
	opts := map[string]dbus.Variant{
		"modal":    dbus.MakeVariant(true),
		"multiple": dbus.MakeVariant(o.Multiple && !o.Directory),
	}
	if o.Directory {
		opts["directory"] = dbus.MakeVariant(true)
	} else {
		addFilters(opts, o.Filters)
	}
	if o.Dir != "" && filepath.IsAbs(o.Dir) && version >= 4 {
		opts["current_folder"] = cpath(o.Dir)
	}
	res, err := chooserRequest(ctx, conn, "OpenFile", parent, cleanText(title), opts)
	if err != nil || res == nil {
		return nil, err
	}
	max := ptypes.MaxDragFiles
	if !o.Multiple || o.Directory {
		max = 1
	}
	return chosenPaths(res, max), nil
}

// SaveFile shows the portal's save dialog (which asks before replacing a
// file). It returns the chosen absolute path, "" and nil when the user
// cancelled.
func SaveFile(ctx context.Context, conn *dbus.Conn, parent string, o ptypes.SaveFileOptions) (string, error) {
	title := o.Title
	if title == "" {
		title = "Save File"
	}
	opts := map[string]dbus.Variant{"modal": dbus.MakeVariant(true)}
	addFilters(opts, o.Filters)
	if name := cleanText(filepath.Base(o.Name)); o.Name != "" && name != "." && name != "/" {
		opts["current_name"] = dbus.MakeVariant(name)
	}
	if o.Dir != "" && filepath.IsAbs(o.Dir) {
		opts["current_folder"] = cpath(o.Dir)
	}
	res, err := chooserRequest(ctx, conn, "SaveFile", parent, cleanText(title), opts)
	if err != nil || res == nil {
		return "", err
	}
	if p := chosenPaths(res, 1); len(p) == 1 {
		return p[0], nil
	}
	return "", nil
}

// fileChooserVersion reads the interface version (0 when unknown).
func fileChooserVersion(ctx context.Context, conn *dbus.Conn) uint32 {
	pctx, cancel := context.WithTimeout(ctx, FileChooserCallTimeout)
	defer cancel()
	v, err := conn.GetProperty(pctx, portalDest, portalPath, fileChooserIf, "version")
	if err != nil {
		return 0
	}
	u, _ := unwrap(v).(uint32)
	return u
}

// cpath encodes a path as the portal's NUL-terminated byte string.
func cpath(p string) dbus.Variant {
	return dbus.Variant{Sig: "ay", Value: append([]byte(filepath.Clean(p)), 0)}
}

func cleanText(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > maxChooserText {
		s = s[:maxChooserText]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// caseFold turns a glob pattern into a case-insensitive one ("*.png" ->
// "*.[pP][nN][gG]"): portal backends match patterns case-sensitively.
func caseFold(p string) string {
	var b strings.Builder
	bracket := false
	for _, r := range p {
		switch {
		case r == '[':
			bracket = true
		case r == ']':
			bracket = false
		}
		lo, up := strings.ToLower(string(r)), strings.ToUpper(string(r))
		if bracket || lo == up || r == '[' || r == ']' {
			b.WriteRune(r)
			continue
		}
		b.WriteString("[" + lo + up + "]")
	}
	return b.String()
}

// addFilters sets "filters" a(sa(us)) and "current_filter" (the first
// one), with "All files" after the given filters.
func addFilters(opts map[string]dbus.Variant, filters []ptypes.FileFilter) {
	var list []any
	for _, f := range filters {
		if len(list) >= maxChooserFilters {
			break
		}
		var entries []any
		var names []string
		for _, p := range f.Patterns {
			if len(entries) >= maxChooserPatterns {
				break
			}
			p = cleanText(p)
			if p == "" || len(p) > 256 {
				continue
			}
			entries = append(entries, dbus.Struct{uint32(0), caseFold(p)})
			names = append(names, p)
		}
		for _, m := range f.MIME {
			if len(entries) >= maxChooserPatterns {
				break
			}
			m = strings.ToLower(cleanText(m))
			if m == "" || len(m) > 256 || !strings.Contains(m, "/") {
				continue
			}
			entries = append(entries, dbus.Struct{uint32(1), m})
			if len(f.Patterns) == 0 {
				names = append(names, m)
			}
		}
		if len(entries) == 0 {
			continue
		}
		name := cleanText(f.Name)
		if name == "" {
			name = cleanText(strings.Join(names, ", "))
		}
		list = append(list, dbus.Struct{name, entries})
	}
	if len(list) == 0 {
		return
	}
	list = append(list, dbus.Struct{i18n.T("xdgportal.all_files", "All files"), []any{dbus.Struct{uint32(0), "*"}}})
	opts["filters"] = dbus.Variant{Sig: "a(sa(us))", Value: list}
	opts["current_filter"] = dbus.Variant{Sig: "(sa(us))", Value: list[0]}
}

// chooserRequest calls OpenFile or SaveFile and waits for its Response.
// It returns the results (nil, nil when cancelled).
func chooserRequest(ctx context.Context, conn *dbus.Conn, member, parent, title string,
	opts map[string]dbus.Variant) (map[string]dbus.Variant, error) {
	token := newToken()
	opts["handle_token"] = dbus.MakeVariant(token)
	expected := dbus.ObjectPath(requestPath + senderPath(conn.UniqueName()) + "/" + token)
	cctx, cancel := context.WithTimeout(ctx, FileChooserCallTimeout)
	defer cancel()
	// Subscribe before calling, so that the Response cannot be missed.
	sub, err := conn.Subscribe(cctx, dbus.MatchRule{Sender: portalDest, Interface: requestIf, Member: "Response"})
	if err != nil {
		return nil, noDialog("%v", err)
	}
	defer sub.Close()
	reply, err := conn.Call(cctx, portalDest, portalPath, fileChooserIf, member, "ssa{sv}", parent, title, opts)
	if err != nil {
		return nil, noDialog("%s: %v", member, err)
	}
	handle := expected
	if reply.Signature == "o" && len(reply.Body) == 1 {
		if p, ok := reply.Body[0].(dbus.ObjectPath); ok {
			handle = p
		}
	}
	for {
		select {
		case m, ok := <-sub.C():
			if !ok {
				return nil, noDialog("bus connection closed")
			}
			if m.Path != handle && m.Path != expected {
				continue
			}
			if m.Signature != "ua{sv}" || len(m.Body) != 2 {
				return nil, noDialog("malformed %s response", member)
			}
			code, _ := m.Body[0].(uint32)
			switch code {
			case 0:
				return variantMap(m.Body[1]), nil
			case 1:
				return nil, nil
			default:
				return nil, noDialog("%s ended (response %d)", member, code)
			}
		case <-ctx.Done():
			cl, ccancel := context.WithTimeout(context.Background(), time.Second)
			conn.Call(cl, portalDest, handle, requestIf, "Close", "")
			ccancel()
			return nil, errors.Join(ptypes.ErrNoFileDialog, ctx.Err())
		case <-conn.Done():
			return nil, noDialog("bus connection closed")
		}
	}
}

// chosenPaths reads the "uris" result as local paths (at most max).
func chosenPaths(res map[string]dbus.Variant, max int) []string {
	list, _ := unwrap(res["uris"]).([]any)
	var out []string
	for i, e := range list {
		if len(out) >= max || i >= 4*ptypes.MaxDragFiles {
			break
		}
		s, ok := e.(string)
		if !ok {
			continue
		}
		if p, ok := urilist.FilePath(s); ok {
			out = append(out, p)
		}
	}
	return out
}
