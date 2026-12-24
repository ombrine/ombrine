package webapi

import (
	"browser/platform/gpu/client"
	"browser/platform/gpu/proto"
)

// The GPU helper client behind glOpenGPU (Linux; Available reports false
// elsewhere and with the nogpu build tag).
func init() {
	webglGPUAvailable = client.Available
	webglGPUOpen = func(version int, flags proto.ContextFlag, width, height int, site string) (proto.Conn, error) {
		return client.Open(client.OpenOptions{Version: version, Flags: flags, Width: width, Height: height, Site: site})
	}
}
