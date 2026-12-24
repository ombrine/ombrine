//go:build !(linux && !android && (amd64 || arm64)) || novaapi || nogpu

package vaapi

// Device is unavailable on this platform or build.
type Device struct{}

// Probe reports no devices.
func Probe() []DeviceInfo { return nil }

// OpenDevice always fails with ErrUnavailable.
func OpenDevice(path string) (*Device, error) { return nil, ErrUnavailable }

// FindDevice always fails with ErrUnavailable.
func FindDevice(codec string, encode bool) (*Device, Capability, error) {
	return nil, Capability{}, ErrUnavailable
}

// Info returns nothing.
func (d *Device) Info() DeviceInfo { return DeviceInfo{} }

// Release does nothing.
func (d *Device) Release() {}
