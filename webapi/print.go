package webapi

// PrintHost may be implemented by a Host to support window.print(): Print
// asks the browser to show its print dialog (it does not block; the
// engine fires beforeprint/afterprint around the print session).
type PrintHost interface {
	Print()
}
