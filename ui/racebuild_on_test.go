//go:build race

package ui

// raceSlowdown scales the wall-clock bounds of the tests' waits (uiWait):
// the race detector slows code down 5-20x.
const raceSlowdown = 4
