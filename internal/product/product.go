// Package product holds the macOS app bundle's names: the macOS menu bar,
// the app bundle (cmd/mkapp, cmd/browser/darwin/Info.plist) and the
// quarantine agent name use these. The values come from internal/brand,
// the single source of the product's name; new code should import brand.
package product

import "browser/internal/brand"

const (
	// Name is the product name shown to users (menus, bundle name).
	Name = brand.Name
	// BundleID is the macOS bundle identifier (reverse DNS).
	BundleID = brand.AppID
	// Executable is the program file name inside an app bundle.
	Executable = brand.Name
)
