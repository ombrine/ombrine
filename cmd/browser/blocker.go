package main

import (
	"context"
	"flag"
	"path/filepath"

	"browser/contentblock"
	"browser/netload"
	"browser/profile"
)

// The content blocker in the text modes: -text uses the profile's lists
// and filters as the GUI does (kept up to date the same way), -dump the
// stored copies read-only (no list download for a one-shot dump; the
// built-in starter list when there are none). -block=false turns it off.

var textBlock = flag.Bool("block", true, "-dump and -text: block ads and trackers with the content blocker (profile's lists and filters; off with -block=false)")

// dumpBlocker returns the blocker for -dump (nil: off).
func dumpBlocker(profileDir string) netload.Blocker {
	if !*textBlock {
		return nil
	}
	dir := profileDir
	if dir == "" {
		d, err := profile.DefaultDir()
		if err != nil {
			return contentblock.New(contentblock.Options{})
		}
		dir = d
	}
	prefs, _ := profile.ReadPrefs(dir)
	if !prefs.ContentBlocking {
		return nil
	}
	pol := contentblock.Policy{Enabled: true, Lists: prefs.BlockLists}
	return contentblock.New(contentblock.Options{ReadOnlyDir: filepath.Join(dir, contentblock.DirName), Policy: &pol})
}

// tuiLoader returns the -text loader with the profile's content blocker
// (nil, func(){}: off) and the func stopping its list updates.
func tuiLoader(prof *profile.Profile) (*netload.Loader, func()) {
	if !*textBlock || prof == nil {
		return nil, func() {}
	}
	svc, unsub := contentblock.NewForProfile(prof, contentblock.HTTPFetcher(contentblock.ListLoader(prof)))
	ctx, cancel := context.WithCancel(context.Background())
	svc.Start(ctx)
	l := prof.NewLoader()
	l.Blocker = svc
	return l, func() { cancel(); unsub() }
}
