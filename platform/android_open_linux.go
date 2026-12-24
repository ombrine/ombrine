package platform

import "browser/platform/android"

// openAndroid connects to the Android app's Java shell (platform/android).
func openAndroid() (Window, error) {
	w, err := android.Open()
	if err != nil {
		return nil, err
	}
	return w, nil
}
