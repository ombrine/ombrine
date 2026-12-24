package wasm

import "browser/wasm/internal/wazero/api"

// coreExtra maps the M2 features whose validator flags live next to the
// upstream ones in the vendored api package.
func (f Features) coreExtra() api.CoreFeatures {
	var c api.CoreFeatures
	if f&FeatureRelaxedSIMD != 0 {
		c |= api.CoreFeaturesRelaxedSIMD
	}
	if f&FeatureGC != 0 {
		c |= api.CoreFeaturesGC
	}
	if f&FeatureMultiMemory != 0 {
		c |= api.CoreFeaturesMultiMemory
	}
	if f&FeatureMemory64 != 0 {
		c |= api.CoreFeaturesMemory64
	}
	return c
}
