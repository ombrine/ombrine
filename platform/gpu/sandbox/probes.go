package sandbox

import phelper "browser/platform/helper"

// Probes are the sandbox escape probes (platform/helper.Probes), re-exported
// for the GPU tests.
var Probes = phelper.Probes

// CheckProbes lists the probes whose result is not a denial.
func CheckProbes(res []uint32) []string { return phelper.CheckProbes(res) }

// ProbeSkipped marks a probe that did not run.
const ProbeSkipped = phelper.ProbeSkipped
