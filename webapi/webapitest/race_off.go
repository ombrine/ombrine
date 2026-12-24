//go:build !race

package webapitest

// raceSlowdown scales the default script time limit (see race_on.go).
const raceSlowdown = 1
