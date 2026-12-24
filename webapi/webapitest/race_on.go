//go:build race

package webapitest

// raceSlowdown scales the default script time limit: the race detector
// slows code down 5-20x.
const raceSlowdown = 10
