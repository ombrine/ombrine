# internal/urlpattern — status

WPT `urlpattern/`: 1635/1639 subtests pass (the data-driven suites, compare,
generate, hasRegExpGroups, constructor and percent-encoded credentials all pass).

## Cross-package needs

- `webapi/frames.go` (not ours): `urlpattern-detached-frame-regexp.html` (4
  subtests) gets a frame's `URLPattern` constructor through the cross-window
  membrane, removes the frame, then calls it. The membrane throws "the window of
  this function is closed" for any function of a closed window. The test expects
  objects of a detached realm to keep working.
