//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package mediahelper

import _ "browser/platform/vaapi" // the in-process VA-API backend, served inside the helper

// vaapiBuilt: this build has the VA-API backend; the helper serves it
// and may reach the DRM render nodes.
const vaapiBuilt = true
