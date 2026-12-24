// Package glesbackend links the real GPU server (platform/gpu/gles, the
// only GPU code that uses purego) into the GPU helper role. Import it for
// its side effect, only from binaries that run the helper role:
//
//	import _ "browser/platform/gpu/helper/glesbackend"
//
// cmd/browser does; the browser-side packages (webgl, webapi, engine,
// platform/gpu/client) must not, so purego stays out of their import graph.
// On other systems and with the nogpu tag it is empty.
package glesbackend
