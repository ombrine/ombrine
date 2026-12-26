// C stub implementing the Go/Swift iOS contract (OmbrineStart,
// OmbrineMemoryWarning, OmbrineSetMemLimit) for building and testing the Swift
// shell independently of the Go c-archive.
//
// Speaks the android/PROTOCOL.md framing over the Unix socketpair fd and uses
// anonymous MAP_PRIVATE mmap buffers (premultiplied RGBA) with deferred unmap
// of old generations until the shell ACKs a frame from the new generation.

#include <errno.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/socket.h>
#include <unistd.h>

#define PROTO_VERSION 1
#define MAX_PAYLOAD (1 << 20)
#define NBUF 2
#define MAX_RETIRED_GENS 8

// shell -> browser
#define S_HELLO 1
#define S_CONFIG 2
#define S_TOUCH 3
#define S_KEY 4
#define S_COMMIT 5
#define S_COMPOSE 6
#define S_FINISH 7
#define S_DELETE 8
#define S_ACTION 9
#define S_SELECT 10
#define S_REGION 11
#define S_ACK 12
#define S_BACK 13
#define S_LIFECYCLE 14
#define S_INTENT 16
#define S_REPLY 17

// browser -> shell
#define G_HELLO 101
#define G_BUFFERS 102
#define G_FRAME 103
#define G_TITLE 104
#define G_TEXT_INPUT 105
#define G_LOG 113

typedef struct {
    void *ptr[NBUF];
    size_t buf_size;
    int w;
    int h;
    int stride;
    uint32_t gen;
} buffer_gen_t;

typedef struct {
    int fd;
    char data_dir[1024];
    char cache_dir[1024];
    char lang[256];
    int64_t mem_limit;
    double scale;

    int dark;
    int orientation;
    int visible;
    uint32_t last_seq;
    uint32_t frame_count;
    uint32_t touch_count;
    uint32_t back_count;
    uint32_t unmapped_old_gens;
    uint32_t duplicate_acks;
    int last_touch_x;
    int last_touch_y;
    char url_text[256];

    buffer_gen_t cur;
    buffer_gen_t retired[MAX_RETIRED_GENS];
    int retired_count;
    int has_cur;
    int in_flight[NBUF];
    int free_buf[NBUF];
    int free_head;
    int free_tail;
    int free_count;
} stub_state_t;

typedef struct {
    char cache_dir[1024];
    uint32_t gen;
    int w;
    int h;
    int orientation;
    int dark;
    int visible;
    uint32_t frame_count;
    uint32_t touch_count;
    uint32_t back_count;
    uint32_t unmapped_old_gens;
    uint32_t duplicate_acks;
    int64_t mem_limit;
    int mem_warnings;
    char url_text[256];
} status_snap_t;

static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_mutex_t g_status_mu = PTHREAD_MUTEX_INITIALIZER;
static int g_started = 0;
static int g_mem_warnings = 0;
static int64_t g_mem_limit = 0;
static stub_state_t g_st;
static status_snap_t g_snap;

static void put_u32(uint8_t *p, uint32_t v) {
    p[0] = (uint8_t)(v >> 24);
    p[1] = (uint8_t)(v >> 16);
    p[2] = (uint8_t)(v >> 8);
    p[3] = (uint8_t)(v);
}

static void put_u64(uint8_t *p, uint64_t v) {
    put_u32(p, (uint32_t)(v >> 32));
    put_u32(p + 4, (uint32_t)(v & 0xffffffffu));
}

static uint32_t get_u32(const uint8_t *p) {
    return ((uint32_t)p[0] << 24) | ((uint32_t)p[1] << 16) | ((uint32_t)p[2] << 8) | (uint32_t)p[3];
}

static int write_all(int fd, const uint8_t *buf, size_t len) {
    size_t off = 0;
    while (off < len) {
        ssize_t n = send(fd, buf + off, len - off, 0);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) return -1;
        off += (size_t)n;
    }
    return 0;
}

static int read_all(int fd, uint8_t *buf, size_t len) {
    size_t off = 0;
    while (off < len) {
        ssize_t n = recv(fd, buf + off, len - off, 0);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) return -1;
        off += (size_t)n;
    }
    return 0;
}

static int send_msg(int fd, uint32_t type, const uint8_t *payload, uint32_t len) {
    uint8_t hdr[12];
    put_u32(hdr, type);
    put_u32(hdr + 4, 0);
    put_u32(hdr + 8, len);
    if (write_all(fd, hdr, sizeof(hdr)) != 0) return -1;
    if (len > 0 && write_all(fd, payload, len) != 0) return -1;
    return 0;
}

static void unmap_gen(buffer_gen_t *g) {
    for (int i = 0; i < NBUF; i++) {
        if (g->ptr[i] && g->ptr[i] != MAP_FAILED) {
            munmap(g->ptr[i], g->buf_size);
        }
        g->ptr[i] = NULL;
    }
    g->buf_size = 0;
}

static void free_push(stub_state_t *st, int bi) {
    if (st->free_count >= NBUF) return;
    st->free_buf[st->free_tail] = bi;
    st->free_tail = (st->free_tail + 1) % NBUF;
    st->free_count++;
}

static int free_pop(stub_state_t *st) {
    if (st->free_count <= 0) return -1;
    int bi = st->free_buf[st->free_head];
    st->free_head = (st->free_head + 1) % NBUF;
    st->free_count--;
    return bi;
}

static void fill_rect(uint8_t *dst, int w, int h, int stride,
                      int x0, int y0, int x1, int y1,
                      uint8_t r, uint8_t g, uint8_t b, uint8_t a) {
    if (x0 < 0) x0 = 0;
    if (y0 < 0) y0 = 0;
    if (x1 > w) x1 = w;
    if (y1 > h) y1 = h;
    for (int y = y0; y < y1; y++) {
        uint8_t *row = dst + (size_t)y * (size_t)stride;
        for (int x = x0; x < x1; x++) {
            uint8_t *px = row + (size_t)x * 4;
            px[0] = r;
            px[1] = g;
            px[2] = b;
            px[3] = a;
        }
    }
}

static void flush_status_snap(void) {
    status_snap_t snap;
    pthread_mutex_lock(&g_mu);
    snap = g_snap;
    snap.mem_warnings = g_mem_warnings;
    snap.mem_limit = g_mem_limit;
    pthread_mutex_unlock(&g_mu);

    if (snap.cache_dir[0] == '\0') return;
    char path[1200];
    snprintf(path, sizeof(path), "%s/stub-status.txt", snap.cache_dir);

    pthread_mutex_lock(&g_status_mu);
    FILE *f = fopen(path, "w");
    if (f) {
        fprintf(f,
                "pid=%d\n"
                "gen=%u\n"
                "width=%d\n"
                "height=%d\n"
                "orientation=%d\n"
                "dark=%d\n"
                "visible=%d\n"
                "frames=%u\n"
                "touches=%u\n"
                "backs=%u\n"
                "unmapped_old_gens=%u\n"
                "duplicate_acks=%u\n"
                "mem_limit=%lld\n"
                "mem_warnings=%d\n"
                "url=%s\n",
                (int)getpid(), snap.gen, snap.w, snap.h, snap.orientation,
                snap.dark, snap.visible, snap.frame_count, snap.touch_count,
                snap.back_count, snap.unmapped_old_gens, snap.duplicate_acks,
                (long long)snap.mem_limit, snap.mem_warnings, snap.url_text);
        fclose(f);
    }
    pthread_mutex_unlock(&g_status_mu);
}

static void write_status_file(const stub_state_t *st) {
    pthread_mutex_lock(&g_mu);
    snprintf(g_snap.cache_dir, sizeof(g_snap.cache_dir), "%s", st->cache_dir);
    g_snap.gen = st->cur.gen;
    g_snap.w = st->cur.w;
    g_snap.h = st->cur.h;
    g_snap.orientation = st->orientation;
    g_snap.dark = st->dark;
    g_snap.visible = st->visible;
    g_snap.frame_count = st->frame_count;
    g_snap.touch_count = st->touch_count;
    g_snap.back_count = st->back_count;
    g_snap.unmapped_old_gens = st->unmapped_old_gens;
    g_snap.duplicate_acks = st->duplicate_acks;
    snprintf(g_snap.url_text, sizeof(g_snap.url_text), "%s", st->url_text);
    pthread_mutex_unlock(&g_mu);
    flush_status_snap();
}

static void render_and_present(stub_state_t *st) {
    if (!st->has_cur || !st->visible) return;
    int bi = free_pop(st);
    if (bi < 0) return;

    int w = st->cur.w;
    int h = st->cur.h;
    int stride = st->cur.stride;
    uint8_t *px = (uint8_t *)st->cur.ptr[bi];

    // Background: Vellum (#FFF7E6) in light mode, Ink-gray (#202124) in dark mode.
    if (st->dark) {
        fill_rect(px, w, h, stride, 0, 0, w, h, 0x20, 0x21, 0x24, 0xFF);
    } else {
        fill_rect(px, w, h, stride, 0, 0, w, h, 0xFF, 0xF7, 0xE6, 0xFF);
    }

    int bar_h = h / 11;
    if (bar_h < 64) bar_h = 64;
    if (bar_h > 180) bar_h = 180;

    // Top browser chrome bar in Ombrine Ink (#102B40) + Tide accent (#248D91).
    fill_rect(px, w, h, stride, 0, 0, w, bar_h, 0x10, 0x2B, 0x40, 0xFF);
    fill_rect(px, w, h, stride, 0, bar_h, w, bar_h + 6, 0x24, 0x8D, 0x91, 0xFF);

    // Address pill inside top bar.
    int pad = w / 20;
    fill_rect(px, w, h, stride, pad, bar_h / 4, w - pad, (bar_h * 3) / 4, 0x1A, 0x3D, 0x58, 0xFF);

    // Brand content cards (Sea glass #85E6D0, Tide #248D91, Copper #FFB577).
    int cy = bar_h + h / 14;
    int card_h = h / 6;
    fill_rect(px, w, h, stride, pad, cy, w - pad, cy + card_h, 0x24, 0x8D, 0x91, 0xFF);
    fill_rect(px, w, h, stride, pad + 24, cy + 24, w - pad - 24, cy + card_h - 24, 0x10, 0x2B, 0x40, 0xFF);

    int cy2 = cy + card_h + h / 24;
    int half = (w - pad * 3) / 2;
    fill_rect(px, w, h, stride, pad, cy2, pad + half, cy2 + card_h, 0x85, 0xE6, 0xD0, 0xFF);
    fill_rect(px, w, h, stride, pad * 2 + half, cy2, w - pad, cy2 + card_h, 0xFF, 0xB5, 0x77, 0xFF);

    // RGBA channel calibration bar near bottom: pure Red, Green, Blue bands.
    int sw_y = cy2 + card_h + h / 24;
    int sw_h = h / 14;
    if (sw_h < 32) sw_h = 32;
    int sw_w = (w - pad * 2) / 3;
    fill_rect(px, w, h, stride, pad, sw_y, pad + sw_w, sw_y + sw_h, 0xFF, 0x00, 0x00, 0xFF);
    fill_rect(px, w, h, stride, pad + sw_w, sw_y, pad + sw_w * 2, sw_y + sw_h, 0x00, 0xFF, 0x00, 0xFF);
    fill_rect(px, w, h, stride, pad + sw_w * 2, sw_y, w - pad, sw_y + sw_h, 0x00, 0x00, 0xFF, 0xFF);

    // Touch indicator square if user touched.
    if (st->touch_count > 0) {
        int r = 24;
        fill_rect(px, w, h, stride,
                  st->last_touch_x - r, st->last_touch_y - r,
                  st->last_touch_x + r, st->last_touch_y + r,
                  0xFF, 0xB5, 0x77, 0xFF);
    }

    st->in_flight[bi] = 1;
    st->frame_count++;
    uint8_t frame[32];
    put_u32(frame + 0, st->cur.gen);
    put_u32(frame + 4, (uint32_t)bi);
    put_u32(frame + 8, 0);
    put_u32(frame + 12, 0);
    put_u32(frame + 16, (uint32_t)w);
    put_u32(frame + 20, (uint32_t)h);
    put_u32(frame + 24, st->last_seq);
    put_u32(frame + 28, 0);
    send_msg(st->fd, G_FRAME, frame, sizeof(frame));
    write_status_file(st);
}

static int realloc_buffers(stub_state_t *st, int w, int h) {
    if (w <= 0 || h <= 0 || w > 16384 || h > 16384) return -1;
    int stride = w * 4;
    size_t frame_bytes = (size_t)h * (size_t)stride;
    if (frame_bytes == 0 || frame_bytes > (256u << 20)) return -1;

    buffer_gen_t next;
    memset(&next, 0, sizeof(next));
    next.w = w;
    next.h = h;
    next.stride = stride;
    next.buf_size = frame_bytes;
    next.gen = st->has_cur ? (st->cur.gen + 1) : 1;

    for (int i = 0; i < NBUF; i++) {
        void *m = mmap(NULL, frame_bytes, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON, -1, 0);
        if (m == MAP_FAILED) {
            unmap_gen(&next);
            return -1;
        }
        next.ptr[i] = m;
    }

    // Keep previous generations mapped until the shell ACKs a frame from a
    // newer generation (mirrors Go's mmapPool in platform/android/buffers.go).
    if (st->has_cur) {
        if (st->retired_count >= MAX_RETIRED_GENS) {
            unmap_gen(&next);
            return -1;
        }
        st->retired[st->retired_count++] = st->cur;
    }
    st->cur = next;
    st->has_cur = 1;
    st->free_head = 0;
    st->free_tail = 0;
    st->free_count = 0;
    for (int i = 0; i < NBUF; i++) {
        st->in_flight[i] = 0;
        free_push(st, i);
    }

    // Canonical iOS BUFFERS payload: w, h, stride, gen, nbuf, totalSize + nbuf*(addr u64, size u64).
    uint8_t msg[24 + NBUF * 16];
    put_u32(msg + 0, (uint32_t)w);
    put_u32(msg + 4, (uint32_t)h);
    put_u32(msg + 8, (uint32_t)stride);
    put_u32(msg + 12, next.gen);
    put_u32(msg + 16, NBUF);
    put_u32(msg + 20, (uint32_t)(frame_bytes * NBUF));
    for (int i = 0; i < NBUF; i++) {
        put_u64(msg + 24 + i * 16, (uint64_t)(uintptr_t)next.ptr[i]);
        put_u64(msg + 24 + i * 16 + 8, (uint64_t)frame_bytes);
    }
    return send_msg(st->fd, G_BUFFERS, msg, sizeof(msg));
}

static void *stub_loop(void *arg) {
    stub_state_t *st = (stub_state_t *)arg;
    uint8_t *payload = (uint8_t *)malloc(MAX_PAYLOAD);
    if (!payload) {
        close(st->fd);
        return NULL;
    }

    uint8_t hdr[12];
    while (read_all(st->fd, hdr, sizeof(hdr)) == 0) {
        uint32_t type = get_u32(hdr);
        uint32_t nfds = get_u32(hdr + 4);
        uint32_t len = get_u32(hdr + 8);
        (void)nfds;
        if (len > MAX_PAYLOAD) break;
        if (len > 0 && read_all(st->fd, payload, len) != 0) break;

        switch (type) {
        case S_HELLO: {
            uint8_t reply[8];
            put_u32(reply, PROTO_VERSION);
            put_u32(reply + 4, (uint32_t)getpid());
            send_msg(st->fd, G_HELLO, reply, sizeof(reply));
            break;
        }
        case S_CONFIG: {
            if (len < 52) break;
            int w = (int)get_u32(payload + 0);
            int h = (int)get_u32(payload + 4);
            st->dark = get_u32(payload + 16) != 0;
            st->orientation = (int)get_u32(payload + 48);
            int resized = (!st->has_cur || st->cur.w != w || st->cur.h != h);
            if (resized) {
                if (realloc_buffers(st, w, h) != 0) break;
            }
            render_and_present(st);
            break;
        }
        case S_ACK: {
            if (len < 8) break;
            uint32_t gen = get_u32(payload);
            int bi = (int)get_u32(payload + 4);
            int unmapped_any = 0;
            int kept = 0;
            for (int i = 0; i < st->retired_count; i++) {
                if (st->retired[i].gen < gen) {
                    unmap_gen(&st->retired[i]);
                    st->unmapped_old_gens++;
                    unmapped_any = 1;
                } else {
                    st->retired[kept++] = st->retired[i];
                }
            }
            st->retired_count = kept;
            if (st->has_cur && gen == st->cur.gen) {
                if (bi >= 0 && bi < NBUF) {
                    if (st->in_flight[bi]) {
                        st->in_flight[bi] = 0;
                        free_push(st, bi);
                    } else {
                        st->duplicate_acks++;
                        unmapped_any = 1;
                    }
                }
            }
            if (unmapped_any) {
                write_status_file(st);
            }
            break;
        }
        case S_LIFECYCLE: {
            if (len < 4) break;
            uint32_t lc = get_u32(payload);
            if (lc == 2) {
                st->visible = 0;
                write_status_file(st);
            } else if (lc == 0 || lc == 3) {
                st->visible = 1;
                render_and_present(st);
            }
            break;
        }
        case S_TOUCH: {
            if (len < 48) break;
            uint32_t action = get_u32(payload + 0);
            st->last_seq = get_u32(payload + 12);
            uint32_t n = get_u32(payload + 20);
            if (n >= 1 && (action == 0 || action == 2)) {
                uint32_t xb = get_u32(payload + 28);
                uint32_t yb = get_u32(payload + 32);
                float xf = 0, yf = 0;
                memcpy(&xf, &xb, 4);
                memcpy(&yf, &yb, 4);
                st->last_touch_x = (int)xf;
                st->last_touch_y = (int)yf;
                st->touch_count++;
                render_and_present(st);
            }
            break;
        }
        case S_BACK:
            st->back_count++;
            render_and_present(st);
            break;
        case S_INTENT: {
            if (len >= 8) {
                uint32_t slen = get_u32(payload + 4);
                if (slen > len - 8) slen = len - 8;
                if (slen >= sizeof(st->url_text)) slen = sizeof(st->url_text) - 1;
                memcpy(st->url_text, payload + 8, slen);
                st->url_text[slen] = '\0';
                render_and_present(st);
            }
            break;
        }
        default:
            break;
        }
    }

    // Leave remaining mmap buffers mapped on disconnect (mirrors Go's
    // mmapPool.close) so in-flight Swift readers or retained CoreAnimation
    // layers cannot fault on unmapped memory; the OS reclaims them on exit.
    st->retired_count = 0;
    st->has_cur = 0;
    free(payload);
    close(st->fd);
    return NULL;
}

int32_t OmbrineStart(int32_t fd, const char *dataDir, const char *cacheDir,
                     const char *lang, int64_t memLimitBytes, double scale) {
    if (fd < 0) return -1;
    pthread_mutex_lock(&g_mu);
    if (g_started) {
        pthread_mutex_unlock(&g_mu);
        return -2;
    }
    g_started = 1;
    g_mem_limit = memLimitBytes;
    memset(&g_st, 0, sizeof(g_st));
    g_st.fd = fd;
    g_st.mem_limit = memLimitBytes;
    g_st.scale = scale;
    g_st.visible = 1;
    snprintf(g_st.url_text, sizeof(g_st.url_text), "about:ombrine-stub");
    if (dataDir) snprintf(g_st.data_dir, sizeof(g_st.data_dir), "%s", dataDir);
    if (cacheDir) {
        snprintf(g_st.cache_dir, sizeof(g_st.cache_dir), "%s", cacheDir);
        snprintf(g_snap.cache_dir, sizeof(g_snap.cache_dir), "%s", cacheDir);
    }
    if (lang) snprintf(g_st.lang, sizeof(g_st.lang), "%s", lang);
    pthread_mutex_unlock(&g_mu);

    pthread_t th;
    if (pthread_create(&th, NULL, stub_loop, &g_st) != 0) {
        return -3;
    }
    pthread_detach(th);
    return 0;
}

void OmbrineMemoryWarning(void) {
    pthread_mutex_lock(&g_mu);
    g_mem_warnings++;
    pthread_mutex_unlock(&g_mu);
    flush_status_snap();
}

void OmbrineSetMemLimit(int64_t memLimitBytes) {
    pthread_mutex_lock(&g_mu);
    g_mem_limit = memLimitBytes;
    pthread_mutex_unlock(&g_mu);
    flush_status_snap();
}
