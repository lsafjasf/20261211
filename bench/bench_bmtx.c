#include "../src/bmtx.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <sys/resource.h>

static uint64_t rng_state = 0xD1B54A32D192ED03ull;

static uint64_t xorshift(void)
{
    uint64_t x = rng_state;
    x ^= x << 13;
    x ^= x >> 7;
    x ^= x << 17;
    rng_state = x;
    return x;
}

static double now_sec(void)
{
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (double)ts.tv_sec + (double)ts.tv_nsec * 1e-9;
}

static long peak_rss_kb(void)
{
    struct rusage ru;
    getrusage(RUSAGE_SELF, &ru);
    return ru.ru_maxrss;
}

int main(void)
{
    enum { M = 24, DIM = 2048, REPS = 8 };
    const size_t tight = (DIM + 7u) / 8u;
    const size_t blen = (size_t)DIM * tight;

    const uint8_t **bufs = calloc(M, sizeof(*bufs));
    size_t *lens = calloc(M, sizeof(*lens));
    uint8_t **owned = calloc(M, sizeof(*owned));
    size_t total_payload = 0;

    for (int i = 0; i < M; i++) {
        uint8_t *bits = malloc(blen);
        for (size_t j = 0; j < blen; j++)
            bits[j] = (uint8_t)xorshift();
        uint8_t *buf = NULL;
        size_t len = 0;
        if (bmtx_encode(bits, DIM, DIM, i & 1, 4, 16, &buf, &len) != BMTX_OK) {
            fprintf(stderr, "encode failed\n");
            return 1;
        }
        free(bits);
        owned[i] = buf;
        bufs[i] = buf;
        lens[i] = len;
        total_payload += blen;
    }

    /* baseline: unchecked conversion */
    bmtx_result *res = calloc(M, sizeof(*res));
    double t0 = now_sec();
    for (int r = 0; r < REPS; r++)
        for (int i = 0; i < M; i++) {
            bmtx_decode_unchecked(bufs[i], lens[i], &res[i]);
            bmtx_result_free(&res[i]);
        }
    double t_raw = now_sec() - t0;

    /* full joint validation + conversion */
    t0 = now_sec();
    for (int r = 0; r < REPS; r++)
        for (int i = 0; i < M; i++) {
            if (bmtx_decode(bufs[i], lens[i], &res[i]) != BMTX_OK) {
                fprintf(stderr, "validate+decode failed\n");
                return 1;
            }
            bmtx_result_free(&res[i]);
        }
    double t_full = now_sec() - t0;

    double mb = (double)total_payload * REPS / (1024.0 * 1024.0);
    double tp_raw = mb / t_raw;
    double tp_full = mb / t_full;
    double drop = (tp_raw - tp_full) / tp_raw * 100.0;
    printf("throughput unchecked : %8.1f MB/s\n", tp_raw);
    printf("throughput validated : %8.1f MB/s\n", tp_full);
    printf("throughput drop      : %8.2f%% (limit 12%%)\n", drop);

    /* concurrent batch decode scaling */
    unsigned hw = 8;
    t0 = now_sec();
    for (int r = 0; r < REPS; r++) {
        bmtx_batch_decode(bufs, lens, res, M, hw);
        for (int i = 0; i < M; i++) {
            if (res[i].status != BMTX_OK) {
                fprintf(stderr, "batch decode failed\n");
                return 1;
            }
            bmtx_result_free(&res[i]);
        }
    }
    double t_batch = now_sec() - t0;
    printf("batch decode (%u thr): %8.1f MB/s\n", hw, mb / t_batch);

    /* concurrent batch transpose */
    uint8_t **dsts = calloc(M, sizeof(*dsts));
    const uint8_t **srcs = calloc(M, sizeof(*srcs));
    uint32_t *rows = calloc(M, sizeof(*rows));
    uint32_t *cols = calloc(M, sizeof(*cols));
    for (int i = 0; i < M; i++) {
        srcs[i] = bufs[i] + BMTX_HEADER_SIZE; /* stored payload bits */
        dsts[i] = malloc(blen + 64);
        rows[i] = DIM;
        cols[i] = DIM;
    }
    t0 = now_sec();
    for (int r = 0; r < REPS; r++)
        bmtx_batch_transpose(srcs, dsts, rows, cols, M, hw);
    double t_tr = now_sec() - t0;
    printf("batch transpose      : %8.1f MB/s\n", hw > 0 ? mb / t_tr : 0.0);

    long rss = peak_rss_kb();
    printf("peak RSS             : %8.1f MB (limit 256 MB)\n", rss / 1024.0);

    int fail = 0;
    if (drop > 12.0) {
        printf("FAIL: throughput drop exceeds 12%%\n");
        fail = 1;
    }
    if (rss > 256L * 1024L) {
        printf("FAIL: memory exceeds 256 MB\n");
        fail = 1;
    }

    for (int i = 0; i < M; i++) {
        free(owned[i]);
        free(dsts[i]);
    }
    free(owned);
    free(bufs);
    free(lens);
    free(res);
    free(dsts);
    free(srcs);
    free(rows);
    free(cols);

    printf("RESULT: %s\n", fail ? "FAIL" : "PASS");
    return fail;
}
