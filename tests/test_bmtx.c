#include "../src/bmtx.h"
#include "../src/crc32.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static uint64_t rng_state = 0x9E3779B97F4A7C15ull;

static uint64_t xorshift(void)
{
    uint64_t x = rng_state;
    x ^= x << 13;
    x ^= x >> 7;
    x ^= x << 17;
    rng_state = x;
    return x;
}

static uint32_t rnd(uint32_t lo, uint32_t hi) /* inclusive */
{
    return lo + (uint32_t)(xorshift() % (uint64_t)(hi - lo + 1));
}

static void random_bits(uint8_t *bits, size_t len)
{
    for (size_t i = 0; i < len; i++)
        bits[i] = (uint8_t)xorshift();
}

static uint32_t tight_stride(uint32_t cols)
{
    return (cols + 7u) / 8u;
}

/* Recompute header crc after a header-field mutation (tests only). */
static void fix_header_crc(uint8_t *buf)
{
    uint32_t crc = bmtx_crc32(buf, 24);
    buf[24] = (uint8_t)crc;
    buf[25] = (uint8_t)(crc >> 8);
    buf[26] = (uint8_t)(crc >> 16);
    buf[27] = (uint8_t)(crc >> 24);
}

static void wr32(uint8_t *p, uint32_t v)
{
    p[0] = (uint8_t)v;
    p[1] = (uint8_t)(v >> 8);
    p[2] = (uint8_t)(v >> 16);
    p[3] = (uint8_t)(v >> 24);
}

static int g_fail = 0;

#define CHECK(cond, msg)                                                  \
    do {                                                                  \
        if (!(cond)) {                                                    \
            printf("FAIL %s:%d: %s\n", __FILE__, __LINE__, msg);          \
            g_fail++;                                                     \
        }                                                                 \
    } while (0)

/* Naive bit-by-bit transpose used as reference. */
static void ref_transpose(const uint8_t *src, uint8_t *dst,
                          uint32_t rows, uint32_t cols)
{
    uint32_t ss = tight_stride(cols), ds = tight_stride(rows);
    memset(dst, 0, (size_t)cols * ds);
    for (uint32_t r = 0; r < rows; r++)
        for (uint32_t c = 0; c < cols; c++) {
            int b = (src[(size_t)r * ss + (c >> 3)] >> (c & 7u)) & 1u;
            if (b)
                dst[(size_t)c * ds + (r >> 3)] |= (uint8_t)(1u << (r & 7u));
        }
}

/* ---- 1. legal matrix restoration must be 100% ---- */
static void test_roundtrip(void)
{
    enum { N = 3000 };
    int ok = 0;
    for (int i = 0; i < N; i++) {
        uint32_t rows = rnd(1, 700);
        uint32_t cols = rnd(1, 700);
        int transposed = (int)(xorshift() & 1u);
        uint32_t extra = rnd(0, 5);
        uint32_t pad = rnd(0, 9);
        size_t blen = (size_t)rows * tight_stride(cols);
        uint8_t *bits = malloc(blen);
        random_bits(bits, blen);
        if (cols & 7u) /* keep unused tail bits zero, as a real encoder would */
            for (uint32_t r = 0; r < rows; r++)
                bits[(size_t)r * tight_stride(cols) + tight_stride(cols) - 1] &=
                    (uint8_t)((1u << (cols & 7u)) - 1u);

        uint8_t *buf = NULL;
        size_t len = 0;
        CHECK(bmtx_encode(bits, rows, cols, transposed, extra, pad, &buf, &len) == BMTX_OK,
              "encode");
        bmtx_result res;
        if (bmtx_decode(buf, len, &res) == BMTX_OK &&
            res.bits_len == blen && memcmp(res.bits, bits, blen) == 0)
            ok++;
        else
            CHECK(0, "roundtrip mismatch");
        bmtx_result_free(&res);
        free(buf);
        free(bits);
    }
    printf("roundtrip restoration: %d/%d (%.2f%%)\n", ok, N, 100.0 * ok / N);
    CHECK(ok == N, "restoration rate below 100%");
}

/* ---- 2. layout conflict identification must be 100% ---- */
static void test_layout_conflicts(void)
{
    enum { N = 3000 };
    int detected = 0;
    for (int i = 0; i < N; i++) {
        /* non-square so the two orientations are always distinguishable */
        uint32_t rows = rnd(16, 400);
        uint32_t cols = rnd(16, 400);
        if (rows == cols)
            cols++;
        int kind = (int)rnd(0, 2);
        uint32_t extra = (kind == 2) ? rnd(8, 30) : rnd(0, 3);
        uint32_t pad = rnd(0, 4);
        int transposed = (int)(xorshift() & 1u);

        size_t blen = (size_t)rows * tight_stride(cols);
        uint8_t *bits = malloc(blen);
        random_bits(bits, blen);
        uint8_t *buf = NULL;
        size_t len = 0;
        CHECK(bmtx_encode(bits, rows, cols, transposed, extra, pad, &buf, &len) == BMTX_OK,
              "encode");

        if (kind == 0) {
            /* flip the transpose flag, keep everything else */
            buf[5] ^= BMTX_FLAG_TRANSPOSED;
        } else if (kind == 1) {
            /* stride sized for the opposite orientation only */
            uint32_t need_decl = tight_stride(transposed ? rows : cols);
            uint32_t need_opp = tight_stride(transposed ? cols : rows);
            if (need_opp >= need_decl) {
                /* opposite orientation needs no less room: a small stride
                 * would be too small for both, so flip the flag instead */
                buf[5] ^= BMTX_FLAG_TRANSPOSED;
            } else {
                wr32(buf + 16, rnd(need_opp, need_decl - 1));
            }
        } else {
            /* stride valid for both, flag flipped: length exposes the lie */
            buf[5] ^= BMTX_FLAG_TRANSPOSED;
        }
        fix_header_crc(buf);

        bmtx_result res;
        bmtx_status st = bmtx_decode(buf, len, &res);
        if (st == BMTX_ERR_LAYOUT_CONFLICT)
            detected++;
        else
            printf("  miss: kind=%d rows=%u cols=%u st=%s\n",
                   kind, rows, cols, bmtx_status_str(st));
        bmtx_result_free(&res);
        free(buf);
        free(bits);
    }
    printf("layout conflict detection: %d/%d (%.2f%%)\n", detected, N, 100.0 * detected / N);
    CHECK(detected == N, "layout conflict identification below 100%");
}

/* ---- 3. error classification accuracy must be >= 99.9% ---- */
typedef enum {
    C_MAGIC, C_VERSION, C_RESERVED, C_FLAGS, C_HEADER_CRC,
    C_DIM_ZERO, C_DIM_HUGE, C_STRIDE_SMALL, C_CONFLICT,
    C_SIZE_TRUNC, C_SIZE_EXTRA, C_PADDING, C_DATA_CRC, C_TRUNCATED,
    C_COUNT
} corrupt_kind;

static const char *kind_name(corrupt_kind k)
{
    static const char *names[C_COUNT] = {
        "magic", "version", "reserved", "flags", "header_crc",
        "dim_zero", "dim_huge", "stride_small", "conflict",
        "size_trunc", "size_extra", "padding", "data_crc", "truncated"
    };
    return names[k];
}

static bmtx_status expected_status(corrupt_kind k)
{
    switch (k) {
    case C_MAGIC:        return BMTX_ERR_MAGIC;
    case C_VERSION:      return BMTX_ERR_VERSION;
    case C_RESERVED:     return BMTX_ERR_RESERVED;
    case C_FLAGS:        return BMTX_ERR_RESERVED;
    case C_HEADER_CRC:   return BMTX_ERR_HEADER_CRC;
    case C_DIM_ZERO:     return BMTX_ERR_DIMENSION;
    case C_DIM_HUGE:     return BMTX_ERR_DIMENSION;
    case C_STRIDE_SMALL: return BMTX_ERR_STRIDE_SMALL;
    case C_CONFLICT:     return BMTX_ERR_LAYOUT_CONFLICT;
    case C_SIZE_TRUNC:   return BMTX_ERR_SIZE_MISMATCH;
    case C_SIZE_EXTRA:   return BMTX_ERR_SIZE_MISMATCH;
    case C_PADDING:      return BMTX_ERR_PADDING_NONZERO;
    case C_DATA_CRC:     return BMTX_ERR_DATA_CRC;
    case C_TRUNCATED:    return BMTX_ERR_TRUNCATED;
    case C_COUNT:        break;
    }
    return BMTX_OK;
}

static void test_classification(void)
{
    enum { N = 20000 };
    int correct = 0;
    int per_kind_bad[C_COUNT] = {0};
    for (int i = 0; i < N; i++) {
        uint32_t rows = rnd(16, 300);
        uint32_t cols = rnd(16, 300);
        while ((rows > cols ? rows - cols : cols - rows) < 5)
            cols += 5;
        uint32_t extra = rnd(0, 2);
        uint32_t pad = rnd(1, 6);
        int transposed = (int)(xorshift() & 1u);

        size_t blen = (size_t)rows * tight_stride(cols);
        uint8_t *bits = malloc(blen);
        random_bits(bits, blen);
        uint8_t *buf = NULL;
        size_t len = 0;
        CHECK(bmtx_encode(bits, rows, cols, transposed, extra, pad, &buf, &len) == BMTX_OK,
              "encode");

        corrupt_kind k = (corrupt_kind)rnd(0, C_COUNT - 1);
        size_t vlen = len;
        switch (k) {
        case C_MAGIC: buf[rnd(0, 3)] ^= 0x5A; break;
        case C_VERSION: buf[4] = (uint8_t)rnd(2, 255); break;
        case C_RESERVED: buf[rnd(6, 7)] ^= 0xA5; break;
        case C_FLAGS: buf[5] |= (uint8_t)(1u << rnd(1, 7)); fix_header_crc(buf); break;
        case C_HEADER_CRC: buf[24] ^= 0xFF; break;
        case C_DIM_ZERO: wr32(buf + 8, 0); fix_header_crc(buf); break;
        case C_DIM_HUGE: wr32(buf + 12, BMTX_MAX_DIM + 1); fix_header_crc(buf); break;
        case C_STRIDE_SMALL: {
            uint32_t a = tight_stride(rows), b = tight_stride(cols);
            uint32_t mn = a < b ? a : b;
            wr32(buf + 16, mn - 1);
            fix_header_crc(buf);
            break;
        }
        case C_CONFLICT:
            buf[5] ^= BMTX_FLAG_TRANSPOSED;
            fix_header_crc(buf);
            break;
        case C_SIZE_TRUNC: vlen = len - rnd(1, 3); break;
        case C_SIZE_EXTRA: vlen = len + rnd(1, 4); break;
        case C_PADDING: buf[len - 1] = 0xFF; break;
        case C_DATA_CRC: buf[BMTX_HEADER_SIZE + rnd(0, (uint32_t)(len - BMTX_HEADER_SIZE - pad - 1))] ^= 0x10; break;
        case C_TRUNCATED: vlen = rnd(0, BMTX_HEADER_SIZE - 1); break;
        case C_COUNT: break;
        }

        bmtx_result res;
        bmtx_status st = bmtx_decode(buf, vlen, &res);
        if (st == expected_status(k))
            correct++;
        else {
            per_kind_bad[k]++;
            if (per_kind_bad[k] <= 2)
                printf("  misclass %s: got %s want %s (rows=%u cols=%u)\n",
                       kind_name(k), bmtx_status_str(st),
                       bmtx_status_str(expected_status(k)), rows, cols);
        }
        bmtx_result_free(&res);
        free(buf);
        free(bits);
    }
    double acc = 100.0 * correct / N;
    printf("error classification: %d/%d (%.3f%%)\n", correct, N, acc);
    CHECK(acc >= 99.9, "classification accuracy below 99.9%");
}

/* ---- 4. a bad matrix must not affect its batch or the next batch ---- */
static void test_fault_isolation(void)
{
    enum { BATCH = 48, ROUNDS = 30 };
    for (int round = 0; round < ROUNDS; round++) {
        const uint8_t *bufs[BATCH];
        size_t lens[BATCH];
        uint8_t *owned[BATCH];
        uint8_t *bits[BATCH];
        size_t blens[BATCH];
        uint32_t rows[BATCH], cols[BATCH];
        int poisoned[BATCH];

        for (int i = 0; i < BATCH; i++) {
            rows[i] = rnd(8, 200);
            cols[i] = rnd(8, 200);
            if (rows[i] == cols[i])
                cols[i]++;
            blens[i] = (size_t)rows[i] * tight_stride(cols[i]);
            bits[i] = malloc(blens[i]);
            random_bits(bits[i], blens[i]);
            if (cols[i] & 7u)
                for (uint32_t r = 0; r < rows[i]; r++)
                    bits[i][(size_t)r * tight_stride(cols[i]) + tight_stride(cols[i]) - 1] &=
                        (uint8_t)((1u << (cols[i] & 7u)) - 1u);
            uint8_t *buf = NULL;
            size_t len = 0;
            CHECK(bmtx_encode(bits[i], rows[i], cols[i], (int)(xorshift() & 1u),
                              rnd(0, 3), rnd(0, 4), &buf, &len) == BMTX_OK, "encode");
            poisoned[i] = (i % 3 == 0);
            if (poisoned[i]) {
                switch (i % 4) {
                case 0: buf[0] ^= 0xFF; break;                    /* magic */
                case 1: buf[5] ^= BMTX_FLAG_TRANSPOSED; fix_header_crc(buf); break;
                case 2: buf[len - 1] = 0xFF; break;               /* padding */
                default: buf[BMTX_HEADER_SIZE] ^= 0x01; break;    /* data crc */
                }
            }
            bufs[i] = buf;
            lens[i] = len;
            owned[i] = buf;
        }

        bmtx_result res[BATCH];
        bmtx_batch_decode(bufs, lens, res, BATCH, 8);
        for (int i = 0; i < BATCH; i++) {
            if (poisoned[i]) {
                CHECK(res[i].status != BMTX_OK, "poisoned matrix decoded as OK");
            } else {
                CHECK(res[i].status == BMTX_OK, "healthy matrix poisoned by neighbour");
                if (res[i].status == BMTX_OK) {
                    CHECK(res[i].bits_len == blens[i] &&
                          memcmp(res[i].bits, bits[i], blens[i]) == 0,
                          "batch result differs from source");
                }
            }
            bmtx_result_free(&res[i]);
        }

        /* the next batch must be completely unaffected */
        bmtx_result res2[BATCH];
        bmtx_batch_decode(bufs, lens, res2, BATCH, 4);
        for (int i = 0; i < BATCH; i++) {
            if (!poisoned[i])
                CHECK(res2[i].status == BMTX_OK, "later batch affected by earlier errors");
            bmtx_result_free(&res2[i]);
            free(owned[i]);
            free(bits[i]);
        }
    }
    printf("fault isolation: OK (%d rounds x %d matrices)\n", ROUNDS, BATCH);
}

/* ---- 5. concurrent batch transpose matches the scalar reference ---- */
static void test_batch_transpose(void)
{
    enum { BATCH = 64 };
    const uint8_t *srcs[BATCH];
    uint8_t *dsts[BATCH];
    uint8_t *refs[BATCH];
    uint32_t rows[BATCH], cols[BATCH];
    uint8_t *owned_src[BATCH];

    for (int i = 0; i < BATCH; i++) {
        rows[i] = rnd(1, 300);
        cols[i] = rnd(1, 300);
        size_t slen = (size_t)rows[i] * tight_stride(cols[i]);
        size_t dlen = (size_t)cols[i] * tight_stride(rows[i]);
        uint8_t *s = malloc(slen);
        random_bits(s, slen);
        owned_src[i] = s;
        srcs[i] = s;
        dsts[i] = malloc(dlen);
        refs[i] = malloc(dlen);
        ref_transpose(s, refs[i], rows[i], cols[i]);
    }
    bmtx_batch_transpose(srcs, dsts, rows, cols, BATCH, 8);
    int ok = 0;
    for (int i = 0; i < BATCH; i++) {
        size_t dlen = (size_t)cols[i] * tight_stride(rows[i]);
        if (memcmp(dsts[i], refs[i], dlen) == 0)
            ok++;
        else
            CHECK(0, "batch transpose mismatch");
        free(owned_src[i]);
        free(dsts[i]);
        free(refs[i]);
    }
    printf("batch transpose: %d/%d correct\n", ok, BATCH);
}

int main(void)
{
    test_roundtrip();
    test_layout_conflicts();
    test_classification();
    test_fault_isolation();
    test_batch_transpose();
    if (g_fail) {
        printf("RESULT: FAIL (%d failures)\n", g_fail);
        return 1;
    }
    printf("RESULT: PASS\n");
    return 0;
}
