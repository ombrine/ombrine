package webapi

// InstallMediaCaptureForTest installs the Media Capture bindings into w
// (the production call sits in installExtAPIs once its owner adds it).
func InstallMediaCaptureForTest(w *Window) { w.installMediaCapture() }
