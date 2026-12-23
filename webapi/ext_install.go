package webapi

// installExtAPIs installs the newer Web APIs that live in their own files.
// It runs after every core interface (DOM, CSSOM, network, canvas) exists,
// so the functions below may add members to classes defined there (for
// example Response.body, Blob.stream, Element.animate, crypto.subtle).
func (w *Window) installExtAPIs() {
	w.installStreams()                                  // streams.go: ReadableStream, WritableStream, TransformStream, ...
	w.installSubtleCrypto()                             // subtle.go: crypto.subtle, CryptoKey
	w.installWebAnimations()                            // waapi.go: Animation, KeyframeEffect, DocumentTimeline, Element.animate
	w.installPerfTimeline()                             // perf_timeline.go: navigation/resource timing, PerformanceObserver
	w.installLocks()                                    // locks.go: navigator.locks
	w.installHighlights()                               // highlight.go: Highlight, CSS.highlights
	w.installARIA()                                     // aria.go: ARIAMixin reflection
	w.installUAData()                                   // uadata.go: navigator.userAgentData
	w.installIsolation()                                // isolation.go: no SharedArrayBuffer without cross-origin isolation
	w.installIndexedDB()                                // idb.go: indexedDB, IDB* interfaces
	w.installStorageManager(w.classes["Navigator"])     // idb.go: navigator.storage
	w.installClipboard()                                // clipboard.go: navigator.clipboard, ClipboardItem, DataTransfer
	w.installPermissions(w.classes["Navigator"])        // clipboard.go: navigator.permissions
	w.installNetworkInformation(w.classes["Navigator"]) // clipboard.go: navigator.connection
	w.installWebAudio()                                 // webaudio.go: AudioContext, OfflineAudioContext, AudioNode, ...
	w.installMediaCapture()                             // mediastream.go, mediadevices.go: MediaStream, navigator.mediaDevices (CaptureAvailable gates it)
	w.installRTC()                                      // rtc_install.go: RTCPeerConnection, ... (only when RTCHost.RTCEnv() is non-nil)
}
