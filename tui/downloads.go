package tui

import (
	"fmt"

	"browser/download"
	"browser/internal/i18n"
)

// The downloads progress line: while downloads run, the right end of the
// status line shows the first one (name, percentage or size, rate) and
// how many others there are. D opens about:downloads.

// downloadProgress is the status line's downloads part ("" when none).
func (a *app) downloadProgress() string { return a.dlLine }

// progressLine describes the active downloads of list.
func progressLine(list []download.Item) string {
	var first *download.Item
	n := 0
	for i := range list {
		it := &list[i]
		if !it.State.Active() {
			continue
		}
		if first == nil {
			first = it
		}
		n++
	}
	if first == nil {
		return ""
	}
	s := "↓ " + first.Name
	switch {
	case first.Waiting != "":
		s += " " + i18n.T("tui.downloads.waiting", "(waiting)")
	case first.Total > 0:
		s += fmt.Sprintf(" %d%%", min(100, first.Received*100/first.Total))
	default:
		s += " " + byteSize(first.Received)
	}
	if first.Speed > 0 {
		s += " " + byteSize(int64(first.Speed)) + "/s"
	}
	if n > 1 {
		s += fmt.Sprintf(" +%d", n-1)
	}
	return s
}

func byteSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d kB", n>>10)
	}
	return fmt.Sprintf("%d B", max(n, 0))
}
