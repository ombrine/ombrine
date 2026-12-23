//go:build !windows && !darwin

package platform

import (
	"context"
	"time"

	"browser/platform/internal/xdgportal"
)

// systemColorScheme follows org.freedesktop.appearance color-scheme from
// the XDG Desktop Portal (session bus). Without a bus or portal the
// scheme is "no preference" (light).
func systemColorScheme() ColorSchemer {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	w, err := xdgportal.WatchSessionBus(ctx)
	if err != nil {
		return staticScheme(ColorSchemeNoPreference)
	}
	return w
}
