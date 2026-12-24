package webapi

// SetCanvasBudgetForTest replaces the per-window canvas pixel budget and
// returns a function restoring it (tests only).
func SetCanvasBudgetForTest(n int64) (restore func()) {
	old := canvasBudget.Swap(n)
	return func() { canvasBudget.Store(old) }
}

// CanvasDecodeImageForTest exposes the createImageBitmap(blob) decoder.
var CanvasDecodeImageForTest = decodeImageBytes
