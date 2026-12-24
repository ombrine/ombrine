//go:build !windows && !darwin && !(js && wasm) && !linux

package platform

import "errors"

// openAndroid: the Android shell only runs Linux binaries.
func openAndroid() (Window, error) {
	return nil, errors.New("platform: the Android shell needs a linux or android build")
}
