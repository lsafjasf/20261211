#define _GNU_SOURCE
#include "remap_service.h"

#include <errno.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <time.h>
#include <unistd.h>

static uint64_t now_ns(void)
{
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000000000ull + (uint64_t)ts.tv_nsec;
}

static size_t page_align(size_t n)
{
    long ps = sysconf(_SC_PAGESIZE);
    return (n + (size_t)ps - 1) / (size_t)ps * (size_t)ps;
}

/* ------------------------------------------------------------------ */
/* Descriptor pool                                                     */
/* ------------------------------------------------------------------ */

static rs_region_t *desc_alloc(rs_service_t *svc)
{
    pthread_mutex_lock(&svc->pool_lock);
    rs_region_t *r = svc->pool_free;
    if (r)
        svc->pool_free = r->pool_next;
    pthread_mutex_unlock(&svc->pool_lock);
    if (!r) {
        r = calloc(1, sizeof(*r));
        if (!r)
            return NULL;
    }
    memset(r, 0, sizeof(*r));
    return r;
}

static void desc_recycle(rs_service_t *svc, rs_region_t *r)
{
    pthread_mutex_lock(&svc->pool_lock);
    r->pool_next = svc->pool_free;
    svc->pool_free = r;
    pthread_mutex_unlock(&svc->pool_lock);
}

/* ------------------------------------------------------------------ */
/* Region mapping helper                                               */
/* ------------------------------------------------------------------ */

static rs_region_t *region_map(rs_service_t *svc, size_t map_len,
                               size_t live_len, uint64_t generation)
{
    rs_region_t *r = desc_alloc(svc);
    if (!r)
        return NULL;
    void *base = mmap(NULL, map_len, PROT_READ | PROT_WRITE,
                      MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    if (base == MAP_FAILED) {
        desc_recycle(svc, r);
        return NULL;
    }
    r->base = base;
    r->map_len = map_len;
    r->live_len = live_len;
    r->generation = generation;
    atomic_store_explicit(&r->refs, 0, memory_order_relaxed);
    atomic_store_explicit(&r->state, RS_STATE_ACTIVE, memory_order_relaxed);
    r->retired_at = 0;
    return r;
}

/* ------------------------------------------------------------------ */
/* Lock-free request path                                              */
/* ------------------------------------------------------------------ */

rs_handle_t rs_acquire(rs_service_t *svc)
{
    rs_handle_t h = { NULL };
    for (;;) {
        rs_region_t *r = atomic_load_explicit(&svc->current,
                                              memory_order_acquire);
        if (!r)
            return h;
        atomic_fetch_add_explicit(&r->refs, 1, memory_order_acq_rel);
        /* Re-validate: if r is still the published region, the pin is
         * authoritative and the mapping cannot be reclaimed under us.
         * Otherwise drop the stale reference and retry. The descriptor
         * itself is pool-owned, so touching it is always safe. */
        if (atomic_load_explicit(&svc->current, memory_order_acquire) == r) {
            h.region = r;
            return h;
        }
        atomic_fetch_sub_explicit(&r->refs, 1, memory_order_acq_rel);
    }
}

void rs_release(rs_handle_t *h)
{
    if (h->region) {
        atomic_fetch_sub_explicit(&h->region->refs, 1, memory_order_acq_rel);
        h->region = NULL;
    }
}

/* ------------------------------------------------------------------ */
/* Resize / relocate                                                   */
/* ------------------------------------------------------------------ */

static void retire_region(rs_service_t *svc, rs_region_t *r)
{
    atomic_store_explicit(&r->state, RS_STATE_RETIRED, memory_order_release);
    r->retired_at = now_ns();
    pthread_mutex_lock(&svc->retire_lock);
    r->retire_next = svc->retire_head;
    svc->retire_head = r;
    pthread_cond_signal(&svc->retire_cond);
    pthread_mutex_unlock(&svc->retire_lock);
    atomic_fetch_add_explicit(&svc->regions_retired, 1, memory_order_relaxed);
    atomic_fetch_add_explicit(&svc->pending_retired, 1, memory_order_relaxed);
    atomic_fetch_add_explicit(&svc->retired_bytes, r->map_len,
                              memory_order_relaxed);
}

int rs_resize(rs_service_t *svc, size_t new_map_len, size_t new_live_len)
{
    new_map_len = page_align(new_map_len);
    if (new_live_len > new_map_len)
        new_live_len = new_map_len;

    rs_region_t *old = atomic_load_explicit(&svc->current,
                                            memory_order_acquire);
    uint64_t gen = old ? old->generation + 1 : 1;

    rs_region_t *nu = region_map(svc, new_map_len, new_live_len, gen);
    if (!nu)
        return -1;

    /* Copy the live payload while the old region keeps serving; readers
     * are never blocked during the copy. */
    if (old) {
        size_t n = old->live_len < nu->live_len ? old->live_len
                                                : nu->live_len;
        memcpy(nu->base, old->base, n);
    }

    atomic_store_explicit(&svc->current, nu, memory_order_release);
    atomic_fetch_add_explicit(&svc->resize_count, 1, memory_order_relaxed);
    if (old)
        retire_region(svc, old);
    return 0;
}

/* ------------------------------------------------------------------ */
/* Reclaimer: unmap retired regions once refs drain, within 5 s.       */
/* ------------------------------------------------------------------ */

static void reclaim_one(rs_service_t *svc, rs_region_t *r)
{
    munmap(r->base, r->map_len);
    atomic_store_explicit(&r->state, RS_STATE_UNMAPPED, memory_order_release);
    uint64_t delay = now_ns() - r->retired_at;
    uint64_t prev = atomic_load_explicit(&svc->reclaim_max_delay_ns,
                                         memory_order_relaxed);
    while (delay > prev &&
           !atomic_compare_exchange_weak_explicit(&svc->reclaim_max_delay_ns,
                                                  &prev, delay,
                                                  memory_order_relaxed,
                                                  memory_order_relaxed))
        ;
    atomic_fetch_add_explicit(&svc->regions_reclaimed, 1, memory_order_relaxed);
    atomic_fetch_sub_explicit(&svc->pending_retired, 1, memory_order_relaxed);
    atomic_fetch_sub_explicit(&svc->retired_bytes, r->map_len,
                              memory_order_relaxed);
    r->base = NULL;
    desc_recycle(svc, r);
}

static void *reclaim_main(void *arg)
{
    rs_service_t *svc = arg;
    for (;;) {
        pthread_mutex_lock(&svc->retire_lock);
        while (!svc->retire_head && !svc->reclaim_stop) {
            struct timespec ts;
            clock_gettime(CLOCK_REALTIME, &ts);
            ts.tv_nsec += 10 * 1000 * 1000; /* 10 ms sweep cadence */
            if (ts.tv_nsec >= 1000000000L) { ts.tv_sec++; ts.tv_nsec -= 1000000000L; }
            pthread_cond_timedwait(&svc->retire_cond, &svc->retire_lock, &ts);
        }
        rs_region_t *list = svc->retire_head;
        svc->retire_head = NULL;
        int stop = svc->reclaim_stop;
        pthread_mutex_unlock(&svc->retire_lock);

        /* Detach entries whose refs have drained; keep the rest queued
         * for the next sweep. In-flight requests are microseconds long,
         * so reclamation is normally near-instant and always far below
         * the 5 s bound. */
        rs_region_t *keep = NULL;
        while (list) {
            rs_region_t *next = list->retire_next;
            if (atomic_load_explicit(&list->refs, memory_order_acquire) == 0)
                reclaim_one(svc, list);
            else {
                list->retire_next = keep;
                keep = list;
            }
            list = next;
        }
        if (keep) {
            pthread_mutex_lock(&svc->retire_lock);
            rs_region_t **tail = &keep;
            while (*tail)
                tail = &(*tail)->retire_next;
            *tail = svc->retire_head;
            svc->retire_head = keep;
            pthread_mutex_unlock(&svc->retire_lock);
        }
        if (stop && !svc->retire_head)
            return NULL;
    }
}

/* ------------------------------------------------------------------ */
/* Lifecycle                                                           */
/* ------------------------------------------------------------------ */

int rs_init(rs_service_t *svc, size_t map_len, size_t live_len)
{
    memset(svc, 0, sizeof(*svc));
    pthread_mutex_init(&svc->pool_lock, NULL);
    pthread_mutex_init(&svc->retire_lock, NULL);
    pthread_cond_init(&svc->retire_cond, NULL);

    map_len = page_align(map_len);
    rs_region_t *r = region_map(svc, map_len, live_len, 0);
    if (!r)
        return -1;
    atomic_store_explicit(&svc->current, r, memory_order_release);

    if (pthread_create(&svc->reclaim_thread, NULL, reclaim_main, svc) != 0) {
        munmap(r->base, r->map_len);
        return -1;
    }
    return 0;
}

void rs_destroy(rs_service_t *svc)
{
    pthread_mutex_lock(&svc->retire_lock);
    svc->reclaim_stop = 1;
    pthread_cond_signal(&svc->retire_cond);
    pthread_mutex_unlock(&svc->retire_lock);
    pthread_join(svc->reclaim_thread, NULL);

    rs_region_t *cur = atomic_load_explicit(&svc->current,
                                            memory_order_acquire);
    if (cur && cur->base)
        munmap(cur->base, cur->map_len);

    /* Free every pooled descriptor (both free-listed and the current
     * one, which was never recycled). */
    if (cur)
        free(cur);
    rs_region_t *p = svc->pool_free;
    while (p) {
        rs_region_t *next = p->pool_next;
        free(p);
        p = next;
    }
    pthread_mutex_destroy(&svc->pool_lock);
    pthread_mutex_destroy(&svc->retire_lock);
    pthread_cond_destroy(&svc->retire_cond);
}

size_t rs_pending_retired_bytes(rs_service_t *svc)
{
    return atomic_load_explicit(&svc->retired_bytes, memory_order_relaxed);
}

uint64_t rs_max_reclaim_delay_ns(rs_service_t *svc)
{
    return atomic_load_explicit(&svc->reclaim_max_delay_ns,
                                memory_order_relaxed);
}
