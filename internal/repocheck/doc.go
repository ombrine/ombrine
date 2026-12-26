// Package repocheck holds repository hygiene tests. It has no code of its
// own: the tests read the working copy's git index directly (no os/exec,
// no git library) and are skipped when there is no .git, as in a source
// archive.
//
// TestNoLargeFiles fails when a tracked file is larger than maxFileSize
// and is not listed in largeFileAllow. A stray 38 MB binary was once
// committed by mistake and stayed in every clone until the history was
// rewritten (2026-12-26); this test catches the next one before it is
// pushed.
package repocheck
