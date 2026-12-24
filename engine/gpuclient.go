package engine

import "browser/platform/gpu/client"

// The GPU helper client behind the GPU WebGL policy (gpupolicy.go,
// gpuhint.go). platform/gpu/client never links purego or GPU drivers;
// the helper process does. Available reports false on other systems and
// with the nogpu build tag.
func init() {
	GPUHelperShutdown = client.Shutdown
	GPUHelperAvailable = func() bool { ok, _ := client.Available(); return ok }
}
