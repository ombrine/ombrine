//go:build linux && !android && (amd64 || arm64) && novaapi && !nogpu

package mediahelper

// vaapiBuilt: -tags novaapi leaves VA-API out; the helper serves the V4L2
// memory-to-memory codecs only and gets no DRM render node.
const vaapiBuilt = false
