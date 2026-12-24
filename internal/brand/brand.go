// Package brand is the single source of the product's name and system
// identifiers, and of its logo (icons.go: embedded PNGs and SVG sources).
// brand.go has no imports and icons.go only standard-library ones
// (embed, image/png), so any package may use it.
//
// What pages see: the User-Agent ends with a coarse product token
// ("... Safari/537.36 Ombrine/0.1") and the client-hints brand list has an
// Ombrine brand, as Edge and Opera do (netload/clienthints.go; owner
// decision). Nothing else exposed to pages names the product: WebGL
// strings (webgl/params.go), multipart boundaries and other navigator
// properties stay Chromium's.
//
// Data written by older versions under the previous name (browser-go) is
// still read: the profile and cache directories (internal/appdirs, package
// profile), the OS keyring items (platform/keyring), signed release
// manifests (internal/release, cmd/release-sign) and profile backups
// (profile/backup). The Legacy* constants name them; new data uses only
// the names below.
package brand

const (
	// Name is the product name shown to users: window titles, menus,
	// about pages, notifications, the system mixer, screen readers.
	Name = "Ombrine"

	// ID is the lowercase name for file and directory names, D-Bus and
	// portal tokens, user agents of non-page clients (the assistant) and
	// release manifest product fields.
	ID = "ombrine"

	// Program is the command's name: the release binaries are ombrine
	// and ombrine.exe (docs/releasing.md; cmd/mkapp bundles it as the
	// app's executable). Usage lines and stderr messages start with it.
	Program = ID

	// AppID is the reverse-DNS application identifier: Wayland app_id,
	// X11 WM_CLASS class, Windows AppUserModelID, macOS bundle
	// identifier, D-Bus names and the .desktop file name.
	AppID = "org.ombrine.Ombrine"

	// Website is the project's home page.
	Website = "https://ombrine.org"

	// ReleasesURL is where new versions are published (GitHub Releases).
	// The browser has no updater and never fetches it: about:version
	// links to it, and people update by hand (docs/updates.md).
	ReleasesURL = "https://github.com/ombrine/ombrine/releases"
)

// Names used by versions released before the rename. Only code that reads
// or migrates data written by those versions uses them.
const (
	// LegacyName was both the display name and the directory name.
	LegacyName = "browser-go"
)
