package hw

import "time"

// ResetRegistry clears backends, installation state and policy (tests).
func ResetRegistry() {
	regMu.Lock()
	backends = nil
	policy = Policy{}
	frozen = nil
	regMu.Unlock()
	installMu.Lock()
	installed = map[string]bool{}
	installMu.Unlock()
}

// RegisterReady runs the registration step of Install again (tests).
func RegisterReady() {
	waitForProbes(time.Second)
	registerReady()
}

// Installed reports whether Install registered key ("dec:<codec>",
// "enc:<codec>") (tests).
func Installed(key string) bool {
	installMu.Lock()
	defer installMu.Unlock()
	return installed[key]
}
