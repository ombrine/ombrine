package main

import "testing"

func TestTempProfileStorage(t *testing.T) {
	for list, want := range map[string]bool{
		"default":            true,
		"default,eval":       true,
		"default,-storage":   false,
		"inspect":            false,
		"inspect,interact":   false,
		" default , upload ": true,
	} {
		if got := tempProfileStorage(list); got != want {
			t.Errorf("tempProfileStorage(%q) = %v, want %v", list, got, want)
		}
	}
}
