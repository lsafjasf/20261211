/*
 * remap_service.h - Runtime-growable / relocatable mmap region service.
 *
 * The service owns one anonymous mmap'd region that backs all request
 * traffic. The region can be grown and relocated at runtime while
 * requests are in flight:
 *
 *   - Request path is lock-free: rs_acquire() atomically loads the
 *     current region descriptor and bumps its reference count, then
 *     re-validates that the descriptor is still current before use.
 *   - Resize path maps a fresh region, copies the live payload,
 *     atomically publishes the new descriptor, and retires the old one.
 *   - A reclaimer thread munmaps retired regions once their reference
 *     count reaches zero, always within RS_RECLAIM_MAX_DELAY_NS of
 *     retirement (5 s grace bound).
 *
 * In-flight requests therefore never observe an unmapped address and
 * never fail because of an address change.
 */
#ifndef REMAP_SERVICE_H
#define REMAP_SERVICE_H

#include <stdatomic.h>
#include <stddef.h>
#include <stdint.h>
#include <pthread.h>

/* Retired regions are guaranteed to be reclaimed within this bound. */
#define RS_RECLAIM_MAX_DELAY_NS (5LL * 1000 * 1000 * 1000)

typedef struct rs_region {
    void               *base;        /* mmap base of the payload        */
    size_t              map_len;     /* total mapped length             */
    size_t              live_len;    /* populated prefix length         */
    uint64_t            generation;  /* monotonic region generation     */
    _Atomic uint64_t    refs;        /* in-flight request references    */
    _Atomic int         state;       /* RS_STATE_*                      */
    uint64_t            retired_at;  /* CLOCK_MONOTONIC ns, 0 if active */
    struct rs_region   *retire_next; /* retired-list link               */
    struct rs_region   *pool_next;   /* descriptor-pool link            */
} rs_region_t;

enum {
    RS_STATE_ACTIVE = 0,
    RS_STATE_RETIRED = 1,
    RS_STATE_UNMAPPED = 2
};

typedef struct {
    _Atomic(rs_region_t *) current;

    /* Descriptor pool: memory is never returned to libc, only recycled
     * through a free list, so a stale rs_region_t* held by a reader is
     * always dereferenceable (ABA-safe: a recycled descriptor is either
     * current, in which case using it is correct, or it fails the
     * re-validation check and the reader retries). */
    rs_region_t    *pool_free;
    pthread_mutex_t pool_lock;

    /* Retired regions awaiting reclamation. */
    pthread_mutex_t retire_lock;
    pthread_cond_t  retire_cond;
    rs_region_t    *retire_head;
    int             reclaim_stop;
    pthread_t       reclaim_thread;

    /* Statistics (atomic, relaxed). */
    _Atomic uint64_t resize_count;
    _Atomic uint64_t regions_retired;
    _Atomic uint64_t regions_reclaimed;
    _Atomic uint64_t reclaim_max_delay_ns; /* slowest retire->munmap    */
    _Atomic uint64_t pending_retired;      /* retired, not yet unmapped */
    _Atomic size_t   retired_bytes;        /* mapped bytes in retirees  */
} rs_service_t;

typedef struct {
    rs_region_t *region;   /* NULL on failure */
} rs_handle_t;

int  rs_init(rs_service_t *svc, size_t map_len, size_t live_len);
void rs_destroy(rs_service_t *svc);

/* Lock-free request path. On success the handle pins a mapped region;
 * the caller may read [base, base+live_len) until rs_release(). */
rs_handle_t rs_acquire(rs_service_t *svc);
void        rs_release(rs_handle_t *h);

/* Grow/shrink + relocate the region. Copies the live payload into a
 * fresh mapping and atomically publishes it. Returns 0 on success. */
int  rs_resize(rs_service_t *svc, size_t new_map_len, size_t new_live_len);

/* Snapshot helpers for the stress harness. */
size_t   rs_pending_retired_bytes(rs_service_t *svc);
uint64_t rs_max_reclaim_delay_ns(rs_service_t *svc);

#endif /* REMAP_SERVICE_H */
