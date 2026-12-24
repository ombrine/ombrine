package textgrid

// FitLabel exposes fitLabel to the external tests.
func FitLabel(s string, room int) string { return string(fitLabel([]rune(s), room)) }
