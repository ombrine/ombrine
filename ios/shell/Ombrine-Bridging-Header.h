#ifndef OMBRINE_BRIDGING_HEADER_H
#define OMBRINE_BRIDGING_HEADER_H

#include <stdint.h>
#include <os/proc.h>
#include "libombrine.h"

// Thin C wrappers normalize Go cgo's generated char*/GoInt64 types against the
// fixed C contract so Swift always sees uniform const char*/int64_t signatures
// for both the real Go c-archive and the C stub.
static inline int32_t ombrine_start_bridge(
    int32_t fd,
    const char *dataDir,
    const char *cacheDir,
    const char *lang,
    int64_t memLimitBytes,
    double scale) {
    return (int32_t)OmbrineStart(
        fd,
        (char *)dataDir,
        (char *)cacheDir,
        (char *)lang,
        memLimitBytes,
        scale);
}

static inline void ombrine_memory_warning_bridge(void) {
    OmbrineMemoryWarning();
}

static inline void ombrine_set_mem_limit_bridge(int64_t memLimitBytes) {
    OmbrineSetMemLimit(memLimitBytes);
}

#endif
