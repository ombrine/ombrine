//go:build !linux

package gctune

func thpAlways() bool { return false }

func prctlTHPDisable(bool) bool { return false }
