package engine

// PDFViewerEnabled implements webapi.PDFViewerHost: a navigation to a PDF
// is shown by the built-in viewer (pdfview.go) whenever the engine
// renders that MIME type instead of downloading it (downloads.go
// canRender). It drives navigator.pdfViewerEnabled, navigator.plugins
// and navigator.mimeTypes.
func (h webHost) PDFViewerEnabled() bool { return canRender("application/pdf") }
