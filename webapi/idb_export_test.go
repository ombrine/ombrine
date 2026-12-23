package webapi

// StorageBucketForTest exposes a window's IndexedDB bucket to the
// external tests.
func StorageBucketForTest(w *Window) StorageBucket { return w.storageBucket() }
