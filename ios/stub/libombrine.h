#ifndef LIBOMBRINE_H
#define LIBOMBRINE_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

extern int32_t OmbrineStart(
    int32_t fd,
    const char *dataDir,
    const char *cacheDir,
    const char *lang,
    int64_t memLimitBytes,
    double scale);

extern void OmbrineMemoryWarning(void);
extern void OmbrineSetMemLimit(int64_t memLimitBytes);

#ifdef __cplusplus
}
#endif

#endif
