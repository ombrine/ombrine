//go:build linux

package membench

import (
	"bufio"
	"fmt"
	"os"
	"runtime/metrics"
	"strconv"
	"strings"
)

// Proc is the memory of one process, in bytes.
type Proc struct {
	Pid     int    `json:"pid"`
	Type    string `json:"type"` // ours; Chromium: browser, renderer, gpu-process, utility, zygote
	RSS     int64  `json:"rss"`
	PSS     int64  `json:"pss"`
	Anon    int64  `json:"anon"`    // RssAnon + VmSwap: the private footprint
	Shmem   int64  `json:"shmem"`   // RssShmem
	File    int64  `json:"file"`    // RssFile
	Private int64  `json:"private"` // Private_Clean + Private_Dirty
	HWM     int64  `json:"hwm"`     // peak RSS
}

// kbFile reads "Key:   123 kB" lines into bytes.
func kbFile(path string) map[string]int64 {
	m := map[string]int64{}
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fs := strings.Fields(v)
		if len(fs) == 0 {
			continue
		}
		n, err := strconv.ParseInt(fs[0], 10, 64)
		if err != nil {
			continue
		}
		if len(fs) > 1 && fs[1] == "kB" {
			n <<= 10
		}
		m[k] = n
	}
	return m
}

// readProc measures process pid.
func readProc(pid int, typ string) Proc {
	st := kbFile(fmt.Sprintf("/proc/%d/status", pid))
	sm := kbFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	return Proc{Pid: pid, Type: typ, RSS: st["VmRSS"], PSS: sm["Pss"], Anon: st["RssAnon"] + st["VmSwap"],
		Shmem: st["RssShmem"], File: st["RssFile"], Private: sm["Private_Clean"] + sm["Private_Dirty"], HWM: st["VmHWM"]}
}

// Go is the Go runtime's view of the process, in bytes.
type Go struct {
	HeapLive     int64   `json:"heap_live"`    // marked live by the last collection
	HeapObjects  int64   `json:"heap_objects"` // live + not yet swept/collected
	HeapGoal     int64   `json:"heap_goal"`
	HeapFree     int64   `json:"heap_free"`
	HeapUnused   int64   `json:"heap_unused"`
	HeapReleased int64   `json:"heap_released"`
	Stacks       int64   `json:"stacks"`
	Metadata     int64   `json:"metadata"`
	Profiling    int64   `json:"profiling"`
	Other        int64   `json:"other"`
	Total        int64   `json:"total"` // mapped by the runtime (released included)
	Goroutines   int64   `json:"goroutines"`
	GCCycles     int64   `json:"gc_cycles"`
	AllocBytes   int64   `json:"alloc_bytes"` // cumulative
	GCCPU        float64 `json:"gc_cpu_s"`    // cumulative
}

func readGo() Go {
	names := []string{
		"/gc/heap/live:bytes", "/memory/classes/heap/objects:bytes", "/gc/heap/goal:bytes",
		"/memory/classes/heap/free:bytes", "/memory/classes/heap/unused:bytes", "/memory/classes/heap/released:bytes",
		"/memory/classes/heap/stacks:bytes", "/memory/classes/os-stacks:bytes",
		"/memory/classes/metadata/other:bytes", "/memory/classes/metadata/mspan/inuse:bytes", "/memory/classes/metadata/mspan/free:bytes",
		"/memory/classes/metadata/mcache/inuse:bytes", "/memory/classes/metadata/mcache/free:bytes",
		"/memory/classes/profiling/buckets:bytes", "/memory/classes/other:bytes", "/memory/classes/total:bytes",
		"/sched/goroutines:goroutines", "/gc/cycles/total:gc-cycles", "/gc/heap/allocs:bytes", "/cpu/classes/gc/total:cpu-seconds",
	}
	s := make([]metrics.Sample, len(names))
	for i, n := range names {
		s[i].Name = n
	}
	metrics.Read(s)
	u := func(i int) int64 {
		if s[i].Value.Kind() == metrics.KindUint64 {
			return int64(s[i].Value.Uint64())
		}
		return 0
	}
	g := Go{HeapLive: u(0), HeapObjects: u(1), HeapGoal: u(2), HeapFree: u(3), HeapUnused: u(4), HeapReleased: u(5),
		Stacks: u(6) + u(7), Metadata: u(8) + u(9) + u(10) + u(11) + u(12), Profiling: u(13), Other: u(14), Total: u(15),
		Goroutines: u(16), GCCycles: u(17), AllocBytes: u(18)}
	if s[19].Value.Kind() == metrics.KindFloat64 {
		g.GCCPU = s[19].Value.Float64()
	}
	return g
}
