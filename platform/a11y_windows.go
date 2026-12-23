//go:build windows

package platform

import "browser/platform/windows"

var _ nativeAccessible = (*windows.Window)(nil) // UI Automation provider (platform/windows/uia_windows.go)
