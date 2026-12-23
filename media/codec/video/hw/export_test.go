package hw

import "time"

// ResetRegistry clears backends, installation state and policy (tests).
func ResetRegistry() {
	regMu.Lock()
	backends = nil
	policy = Policy{}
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
