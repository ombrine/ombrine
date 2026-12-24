package ui

// The Windows spooler's printers in the print preview (GDI through
// internal/winprint), after the IPP/CUPS queues.

func init() { printerSources = append(printerSources, winPrinters) }
