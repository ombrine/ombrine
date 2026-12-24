package gctune

// PhysicalMemory returns the machine's memory in bytes (0 if unknown),
// for budgets that scale with it (engine/bfbudget.go).
func PhysicalMemory() int64 { return physicalMemory() }
