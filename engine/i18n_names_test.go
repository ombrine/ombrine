package engine

import (
	"testing"

	"browser/contentblock"
	"browser/doh"
	"browser/profile"
)

// In English the translated display names are the stored names: their
// sources follow the lists they translate.
func TestI18nNamesEnglish(t *testing.T) {
	for _, l := range contentblock.Catalog {
		if got := ContentListName(l.ID); got != l.Name {
			t.Errorf("list %s: %q, catalog says %q", l.ID, got, l.Name)
		}
	}
	for _, id := range []string{contentblock.BuiltinID, contentblock.UserListID, "own", "", "unknown-list"} {
		if got, want := ContentListName(id), contentblock.ListName(id); got != want {
			t.Errorf("list %q: %q, want %q", id, got, want)
		}
	}
	for _, p := range doh.Providers {
		if got := DoHProviderInfo(p); got != p.Info {
			t.Errorf("provider %s: %q, want %q", p.ID, got, p.Info)
		}
	}
	for _, c := range profile.DefaultContainers {
		if !IsDefaultContainerName(c) || ContainerName(c) != c.Name {
			t.Errorf("container %s: %q", c.ID, ContainerName(c))
		}
		renamed := c
		renamed.Name = "Mine"
		if IsDefaultContainerName(renamed) || ContainerName(renamed) != "Mine" {
			t.Errorf("renamed container %s: %q", c.ID, ContainerName(renamed))
		}
	}
	if IsDefaultContainerName(profile.Container{ID: "c7", Name: "Personal"}) {
		t.Error("a user container named like a default is not a default")
	}
}
