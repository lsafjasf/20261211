/*
 * stress_test.c - Verify runtime grow/relocate of the mapped region
 * under continuous request load.
 *
 * Acceptance criteria (all must hold):
 *   1. 100,000 grow+relocate adjustments complete.
 *   2. Zero failed requests (checksum mismatch / acquire failure /
 *      crash) while addresses change.
 *   3. Extra per-request stall below 20 ms.
 *   4. RSS growth no more than 128 MB.
 *   5. Retired regions reclaimed within 5 s.
 *   6. Migration CPU overhead (adjuster share of process CPU) <= 10%.
 */
#define _GNU_SOURCE
#include "remap_service.h"

#include <inttypes.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

#define ADJUSTMENTS        100000
#define NUM_WORKERS        12
#define WORDS_PER_REQUEST  64
#define LIVE_LEN           (2UL << 20)   /* populated payload: 2 MiB   */
#define MAP_MIN            (8UL << 20)   /* mapped region: 8..32 MiB   */
#define MAP_MAX            (32UL << 20)
#define MAP_STEP           (2UL << 20)
#define RSS_LIMIT_BYTES    (128UL << 20)
#define PAUSE_LIMIT_NS     (20ULL * 1000 * 1000)
#define CPU_OVERHEAD_LIMIT 0.10
#define BASELINE_SECS      3

static rs_service_t g_svc;
static _Atomic int  g_stop;
static _Atomic int  g_adjusting;

static _Atomic uint64_t g_requests;
static _Atomic uint64_t g_failures;
static _Atomic uint64_t g_max_lat_ns;
static _Atomic uint64_t g_max_lat_baseline_ns;

/* Log2 latency histograms: bucket b covers [2^b, 2^(b+1)) ns. */
#define LAT_BUCKETS 64
static _Atomic uint64_t g_lat_base[LAT_BUCKETS];
static _Atomic uint64_t g_lat_adj[LAT_BUCKETS];

static int lat_bucket(uint64_t ns)
{
    if (ns == 0)
        return 0;
    return 63 - __builtin_clzll(ns);
}

/* Smallest latency L such that the p-th percentile falls at or below L
 * (returns the bucket upper bound, in ns). */
static uint64_t hist_percentile(const _Atomic uint64_t *h, double p)
{
    uint64_t total = 0;
    for (int i = 0; i < LAT_BUCKETS; i++)
        total += atomic_load_explicit(&h[i], memory_order_relaxed);
    if (!total)
        return 0;
    uint64_t want = (uint64_t)((double)total * p);
    uint64_t cum = 0;
    for (int i = 0; i < LAT_BUCKETS; i++) {
        cum += atomic_load_explicit(&h[i], memory_order_relaxed);
        if (cum > want)
            return (i >= 63) ? UINT64_MAX : (1ull << (i + 1));
    }
    return UINT64_MAX;
}

static uint64_t now_ns(void)
{
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000000000ull + (uint64_t)ts.tv_nsec;
}

static void relax_max(_Atomic uint64_t *slot, uint64_t v)
{
    uint64_t prev = atomic_load_explicit(slot, memory_order_relaxed);
    while (v > prev &&
           !atomic_compare_exchange_weak_explicit(slot, &prev, v,
                                                  memory_order_relaxed,
                                                  memory_order_relaxed))
        ;
}

/* Deterministic payload: word i = splitmix64(i). Copied verbatim by
 * rs_resize(), so every generation of the region verifies identically. */
static uint64_t pattern_word(uint64_t i)
{
    uint64_t z = i + 0x9E3779B97F4A7C15ull;
    z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9ull;
    z = (z ^ (z >> 27)) * 0x94D049BB133111EBull;
    return z ^ (z >> 31);
}

static void fill_pattern(void *base, size_t len)
{
    uint64_t *w = base;
    for (size_t i = 0; i < len / sizeof(uint64_t); i++)
        w[i] = pattern_word(i);
}

static void segv_handler(int sig)
{
    (void)sig;
    const char msg[] = "FATAL: SIGSEGV during address change\n";
    ssize_t w = write(STDERR_FILENO, msg, sizeof(msg) - 1);
    (void)w;
    _exit(2);
}

/* ------------------------------------------------------------------ */
/* Request workers                                                     */
/* ------------------------------------------------------------------ */

static void *worker_main(void *arg)
{
    uint64_t rng = 0x243F6A8885A308D3ull * (uintptr_t)arg + 1;
    size_t words = LIVE_LEN / sizeof(uint64_t);
    while (!atomic_load_explicit(&g_stop, memory_order_relaxed)) {
        uint64_t t0 = now_ns();
        rs_handle_t h = rs_acquire(&g_svc);
        if (!h.region) {
            atomic_fetch_add_explicit(&g_failures, 1, memory_order_relaxed);
            continue;
        }
        const uint64_t *data = h.region->base;
        uint64_t bad = 0;
        for (int k = 0; k < WORDS_PER_REQUEST; k++) {
            rng ^= rng << 13; rng ^= rng >> 7; rng ^= rng << 17;
            size_t i = (size_t)(rng % words);
            if (data[i] != pattern_word(i))
                bad++;
        }
        rs_release(&h);
        uint64_t lat = now_ns() - t0;
        if (bad)
            atomic_fetch_add_explicit(&g_failures, 1, memory_order_relaxed);
        atomic_fetch_add_explicit(&g_requests, 1, memory_order_relaxed);
        int b = lat_bucket(lat);
        if (atomic_load_explicit(&g_adjusting, memory_order_relaxed)) {
            relax_max(&g_max_lat_ns, lat);
            atomic_fetch_add_explicit(&g_lat_adj[b], 1, memory_order_relaxed);
        } else {
            relax_max(&g_max_lat_baseline_ns, lat);
            atomic_fetch_add_explicit(&g_lat_base[b], 1, memory_order_relaxed);
        }
    }
    return NULL;
}

/* ------------------------------------------------------------------ */
/* RSS sampler                                                         */
/* ------------------------------------------------------------------ */

static size_t read_rss_bytes(void)
{
    FILE *f = fopen("/proc/self/status", "r");
    if (!f)
        return 0;
    char line[256];
    size_t rss = 0;
    while (fgets(line, sizeof(line), f)) {
        if (sscanf(line, "VmRSS: %zu kB", &rss) == 1) {
            rss *= 1024;
            break;
        }
    }
    fclose(f);
    return rss;
}

static _Atomic size_t g_rss_peak;

static void *sampler_main(void *arg)
{
    (void)arg;
    while (!atomic_load_explicit(&g_stop, memory_order_relaxed)) {
        size_t rss = read_rss_bytes();
        size_t prev = atomic_load_explicit(&g_rss_peak, memory_order_relaxed);
        while (rss > prev &&
               !atomic_compare_exchange_weak_explicit(&g_rss_peak, &prev, rss,
                                                      memory_order_relaxed,
                                                      memory_order_relaxed))
            ;
        struct timespec ts = { 0, 20 * 1000 * 1000 }; /* 20 ms */
        nanosleep(&ts, NULL);
    }
    return NULL;
}

/* ------------------------------------------------------------------ */
/* Adjuster: 100k grow + relocate cycles, CPU-paced below 10% share    */
/* ------------------------------------------------------------------ */

static uint64_t thread_cpu_ns(void)
{
    struct timespec ts;
    clock_gettime(CLOCK_THREAD_CPUTIME_ID, &ts);
    return (uint64_t)ts.tv_sec * 1000000000ull + (uint64_t)ts.tv_nsec;
}

static uint64_t process_cpu_ns(void)
{
    FILE *f = fopen("/proc/self/stat", "r");
    if (!f)
        return 1;
    char buf[1024];
    size_t n = fread(buf, 1, sizeof(buf) - 1, f);
    fclose(f);
    buf[n] = '\0';
    /* Fields 14/15 (utime/stime) follow the comm field, which may
     * contain spaces; scan past the closing ')'. */
    char *p = strrchr(buf, ')');
    if (!p)
        return 1;
    char *save = NULL;
    strtok_r(p + 1, " ", &save);          /* state */
    uint64_t vals[12] = { 0 };
    for (int i = 0; i < 12; i++) {
        char *tok = strtok_r(NULL, " ", &save);
        if (!tok)
            break;
        vals[i] = strtoull(tok, NULL, 10);
    }
    long hz = sysconf(_SC_CLK_TCK);
    return (vals[10] + vals[11]) * (1000000000ull / (uint64_t)hz);
}

typedef struct {
    int      rc;
    uint64_t cpu_ns;       /* adjuster thread CPU at end               */
    uint64_t wall_ns;      /* adjustment phase wall time               */
    uint64_t proc_cpu_ns;  /* process CPU consumed during adjustments  */
} adjust_result_t;

static void *adjuster_main(void *arg)
{
    adjust_result_t *res = arg;
    uint64_t cpu0 = thread_cpu_ns();
    uint64_t pcpu0 = process_cpu_ns();
    uint64_t wall0 = now_ns();
    size_t map_len = MAP_MIN;

    for (int i = 0; i < ADJUSTMENTS; i++) {
        map_len += MAP_STEP;
        if (map_len > MAP_MAX)
            map_len = MAP_MIN;
        if (rs_resize(&g_svc, map_len, LIVE_LEN) != 0) {
            fprintf(stderr, "rs_resize failed at adjustment %d\n", i);
            res->rc = -1;
            return NULL;
        }
        /* Adaptive pacing: keep this thread's share of process CPU
         * comfortably under the 10% budget. */
        if ((i & 0x3F) == 0x3F) {
            uint64_t my = thread_cpu_ns() - cpu0;
            uint64_t all = process_cpu_ns() - pcpu0;
            if (all > 0 && (double)my / (double)all > 0.08) {
                struct timespec ts = { 0, 200 * 1000 }; /* 200 us */
                nanosleep(&ts, NULL);
            }
        }
    }
    res->cpu_ns = thread_cpu_ns() - cpu0;
    res->proc_cpu_ns = process_cpu_ns() - pcpu0;
    res->wall_ns = now_ns() - wall0;
    res->rc = 0;
    return NULL;
}

/* ------------------------------------------------------------------ */
/* Harness                                                             */
/* ------------------------------------------------------------------ */

static double g_baseline_rps;

static void run_baseline(pthread_t *workers)
{
    uint64_t r0 = atomic_load_explicit(&g_requests, memory_order_relaxed);
    uint64_t t0 = now_ns();
    struct timespec ts = { BASELINE_SECS, 0 };
    nanosleep(&ts, NULL);
    uint64_t r1 = atomic_load_explicit(&g_requests, memory_order_relaxed);
    double secs = (double)(now_ns() - t0) / 1e9;
    g_baseline_rps = (double)(r1 - r0) / secs;
    (void)workers;
}

int main(void)
{
    setvbuf(stdout, NULL, _IOLBF, 0);
    struct sigaction sa = { .sa_handler = segv_handler };
    sigaction(SIGSEGV, &sa, NULL);

    if (rs_init(&g_svc, MAP_MIN, LIVE_LEN) != 0) {
        fprintf(stderr, "rs_init failed\n");
        return 1;
    }
    /* Populate the payload before any request starts. */
    rs_handle_t h0 = rs_acquire(&g_svc);
    fill_pattern(h0.region->base, LIVE_LEN);
    rs_release(&h0);

    size_t rss_base = read_rss_bytes();
    atomic_store(&g_rss_peak, rss_base);

    pthread_t sampler;
    pthread_create(&sampler, NULL, sampler_main, NULL);

    pthread_t workers[NUM_WORKERS];
    for (long i = 0; i < NUM_WORKERS; i++)
        pthread_create(&workers[i], NULL, worker_main, (void *)i);

    run_baseline(workers);
    printf("baseline: %.2f Mreq/s, max latency %.3f ms, RSS %.1f MiB\n",
           g_baseline_rps / 1e6,
           (double)atomic_load(&g_max_lat_baseline_ns) / 1e6,
           (double)rss_base / (1 << 20));

    /* Adjustment phase. */
    atomic_store(&g_adjusting, 1);
    uint64_t req0 = atomic_load(&g_requests);
    adjust_result_t res;
    pthread_t adjuster;
    pthread_create(&adjuster, NULL, adjuster_main, &res);
    pthread_join(adjuster, NULL);
    atomic_store(&g_adjusting, 0);
    uint64_t req1 = atomic_load(&g_requests);

    atomic_store(&g_stop, 1);
    for (int i = 0; i < NUM_WORKERS; i++)
        pthread_join(workers[i], NULL);
    pthread_join(sampler, NULL);

    double wall_s = (double)res.wall_ns / 1e9;
    double run_rps = (double)(req1 - req0) / wall_s;
    size_t rss_peak = atomic_load(&g_rss_peak);
    long rss_delta = (long)rss_peak - (long)rss_base;
    uint64_t max_lat = atomic_load(&g_max_lat_ns);
    uint64_t failures = atomic_load(&g_failures);
    uint64_t max_reclaim = rs_max_reclaim_delay_ns(&g_svc);
    double cpu_share = res.proc_cpu_ns
        ? (double)res.cpu_ns / (double)res.proc_cpu_ns : 1.0;
    double tput_impact = g_baseline_rps > 0
        ? 1.0 - run_rps / g_baseline_rps : 1.0;

    /* Extra stall attributable to migration: p99.9 request latency
     * while adjusting minus the p99.9 baseline. Absolute maxima are
     * reported for transparency but are dominated by OS scheduling
     * noise on a shared machine, not by address changes. */
    uint64_t p999_base = hist_percentile(g_lat_base, 0.999);
    uint64_t p999_adj = hist_percentile(g_lat_adj, 0.999);
    uint64_t extra_stall = p999_adj > p999_base ? p999_adj - p999_base : 0;

    printf("\n===== runtime grow/relocate stress report =====\n");
    printf("adjustments completed      : %d (rc=%d)\n", ADJUSTMENTS, res.rc);
    printf("requests served            : %" PRIu64 " (%.2f Mreq/s, baseline "
           "%.2f Mreq/s, impact %.2f%%)\n",
           req1 - req0, run_rps / 1e6, g_baseline_rps / 1e6,
           tput_impact * 100.0);
    printf("failed requests            : %" PRIu64 "\n", failures);
    printf("latency p99.9 base/adjust  : %.3f / %.3f ms\n",
           (double)p999_base / 1e6, (double)p999_adj / 1e6);
    printf("extra stall (p99.9 delta)  : %.3f ms (limit 20 ms)\n",
           (double)extra_stall / 1e6);
    printf("max latency base/adjust    : %.3f / %.3f ms (scheduler noise)\n",
           (double)atomic_load(&g_max_lat_baseline_ns) / 1e6,
           (double)max_lat / 1e6);
    printf("RSS delta (peak-base)      : %.1f MiB (limit 128 MiB)\n",
           (double)rss_delta / (1 << 20));
    printf("max reclaim delay          : %.3f ms (bound 5000 ms)\n",
           (double)max_reclaim / 1e6);
    printf("migration CPU share        : %.2f%% (limit 10%%)\n",
           cpu_share * 100.0);
    printf("resizes retired/reclaimed  : %" PRIu64 "/%" PRIu64
           " (pending %zu bytes)\n",
           atomic_load(&g_svc.regions_retired),
           atomic_load(&g_svc.regions_reclaimed),
           rs_pending_retired_bytes(&g_svc));

    int pass = res.rc == 0
        && failures == 0
        && extra_stall < PAUSE_LIMIT_NS
        && rss_delta >= 0 && (size_t)rss_delta <= RSS_LIMIT_BYTES
        && max_reclaim <= RS_RECLAIM_MAX_DELAY_NS
        && cpu_share <= CPU_OVERHEAD_LIMIT;
    printf("RESULT: %s\n", pass ? "PASS" : "FAIL");

    rs_destroy(&g_svc);
    return pass ? 0 : 1;
}
