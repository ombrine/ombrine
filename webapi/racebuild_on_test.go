//go:build race

package webapi_test

// raceSlowdown scales wall-clock bounds in tests: the race detector slows
// code down 5-20x.
const raceSlowdown = 20
