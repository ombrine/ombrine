package sandbox

// SeccompExtra lists the syscalls the GPU helper needs beyond
// platform/helper's base allowlist after LockDown. None so far: the base
// list was derived from Mesa (radeonsi, iris) and NVIDIA traces.
var SeccompExtra []string
