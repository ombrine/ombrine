package x11

import "browser/platform/internal/ptypes"

var _ ptypes.TitleBarThemer = (*Window)(nil)

// SetTitleBarDark sets _GTK_THEME_VARIANT ("dark" or "light") on the
// window: GNOME's mutter and other GTK-aware window managers then draw
// a matching title bar (platform.TitleBarThemer). Others ignore it.
func (w *Window) SetTitleBarDark(dark bool) {
	atoms, err := w.c.internAtoms([]string{"_GTK_THEME_VARIANT"}, false)
	if err != nil || len(atoms) != 1 || atoms[0] == 0 || w.atoms.utf8String == 0 {
		return
	}
	v := "light"
	if dark {
		v = "dark"
	}
	w.c.changeProperty(propModeReplace, w.id, atoms[0], w.atoms.utf8String, 8, []byte(v))
}
