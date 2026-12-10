#include "bmtx.h"
#include "crc32.h"

#include <stdlib.h>
#include <string.h>
#include <pthread.h>

#define BMTX_MAGIC0 'B'
#define BMTX_MAGIC1 'M'
#define BMTX_MAGIC2 'X'
#define BMTX_MAGIC3 '1'

static uint32_t rd32(const uint8_t *p)
{
    return (uint32_t)p[0] | ((uint32_t)p[1] << 8) |
           ((uint32_t)p[2] << 16) | ((uint32_t)p[3] << 24);
}

static void wr32(uint8_t *p, uint32_t v)
{
    p[0] = (uint8_t)v;
    p[1] = (uint8_t)(v >> 8);
    p[2] = (uint8_t)(v >> 16);
    p[3] = (uint8_t)(v >> 24);
}

static uint32_t stored_rows_for(uint32_t rows, uint32_t cols, int transposed)
{
    return transposed ? cols : rows;
}

static uint32_t stored_bits_per_row(uint32_t rows, uint32_t cols, int transposed)
{
    return transposed ? rows : cols;
}

static uint32_t min_stride(uint32_t rows, uint32_t cols, int transposed)
{
    return (stored_bits_per_row(rows, cols, transposed) + 7u) / 8u;
}

const char *bmtx_status_str(bmtx_status st)
{
    switch (st) {
    case BMTX_OK:                 return "OK";
    case BMTX_ERR_TRUNCATED:      return "TRUNCATED";
    case BMTX_ERR_MAGIC:          return "BAD_MAGIC";
    case BMTX_ERR_VERSION:        return "BAD_VERSION";
    case BMTX_ERR_RESERVED:       return "BAD_RESERVED";
    case BMTX_ERR_HEADER_CRC:     return "HEADER_CRC_MISMATCH";
    case BMTX_ERR_DIMENSION:      return "BAD_DIMENSION";
    case BMTX_ERR_STRIDE_SMALL:   return "STRIDE_TOO_SMALL";
    case BMTX_ERR_LAYOUT_CONFLICT:return "LAYOUT_CONFLICT";
    case BMTX_ERR_SIZE_MISMATCH:  return "SIZE_MISMATCH";
    case BMTX_ERR_PADDING_NONZERO:return "PADDING_NONZERO";
    case BMTX_ERR_DATA_CRC:       return "DATA_CRC_MISMATCH";
    case BMTX_ERR_NOMEM:          return "OUT_OF_MEMORY";
    }
    return "UNKNOWN";
}

/*
 * Joint validation. Check order is part of the error taxonomy contract:
 * structural header checks first, then the stride/flag/length joint rules,
 * then tail padding, then the data checksum.
 */
bmtx_status bmtx_validate(const uint8_t *buf, size_t len, bmtx_meta *meta)
{
    if (len < BMTX_HEADER_SIZE)
        return BMTX_ERR_TRUNCATED;
    if (buf[0] != BMTX_MAGIC0 || buf[1] != BMTX_MAGIC1 ||
        buf[2] != BMTX_MAGIC2 || buf[3] != BMTX_MAGIC3)
        return BMTX_ERR_MAGIC;
    if (buf[4] != BMTX_VERSION)
        return BMTX_ERR_VERSION;
    if (buf[6] != 0 || buf[7] != 0)
        return BMTX_ERR_RESERVED;
    if (bmtx_crc32(buf, 24) != rd32(buf + 24))
        return BMTX_ERR_HEADER_CRC;

    uint8_t flags = buf[5];
    if (flags & ~(uint8_t)BMTX_FLAG_TRANSPOSED)
        return BMTX_ERR_RESERVED;

    bmtx_meta m;
    m.rows = rd32(buf + 8);
    m.cols = rd32(buf + 12);
    m.row_stride = rd32(buf + 16);
    m.tail_pad = rd32(buf + 20);
    m.transposed = (uint8_t)(flags & BMTX_FLAG_TRANSPOSED);

    if (m.rows == 0 || m.cols == 0 || m.rows > BMTX_MAX_DIM || m.cols > BMTX_MAX_DIM)
        return BMTX_ERR_DIMENSION;

    uint32_t need_decl = min_stride(m.rows, m.cols, m.transposed);
    uint32_t need_opp  = min_stride(m.rows, m.cols, !m.transposed);

    /* Joint stride/flag rule: a stride that only fits the opposite
     * orientation is a layout conflict, not a generic stride error. */
    if (m.row_stride < need_decl)
        return (m.row_stride >= need_opp) ? BMTX_ERR_LAYOUT_CONFLICT
                                          : BMTX_ERR_STRIDE_SMALL;

    uint64_t data_decl = (uint64_t)stored_rows_for(m.rows, m.cols, m.transposed) * m.row_stride;
    uint64_t data_opp  = (uint64_t)stored_rows_for(m.rows, m.cols, !m.transposed) * m.row_stride;
    uint64_t total_decl = BMTX_HEADER_SIZE + data_decl + m.tail_pad;
    uint64_t total_opp  = BMTX_HEADER_SIZE + data_opp + m.tail_pad;

    /* Joint length/flag rule: a buffer sized exactly for the opposite
     * orientation means the flag and the payload disagree. */
    if ((uint64_t)len != total_decl)
        return ((uint64_t)len == total_opp) ? BMTX_ERR_LAYOUT_CONFLICT
                                            : BMTX_ERR_SIZE_MISMATCH;

    const uint8_t *pad = buf + BMTX_HEADER_SIZE + data_decl;
    for (uint32_t i = 0; i < m.tail_pad; i++)
        if (pad[i] != 0)
            return BMTX_ERR_PADDING_NONZERO;

    uint32_t want_crc = rd32(buf + 28);
    if (bmtx_crc32(buf + BMTX_HEADER_SIZE, (size_t)data_decl) != want_crc) {
        /* Last resort: the payload may have been written with the opposite
         * orientation while the header kept the declared one. */
        if ((uint64_t)len == total_opp &&
            bmtx_crc32(buf + BMTX_HEADER_SIZE, (size_t)data_opp) == want_crc)
            return BMTX_ERR_LAYOUT_CONFLICT;
        return BMTX_ERR_DATA_CRC;
    }

    if (meta)
        *meta = m;
    return BMTX_OK;
}

static int get_bit(const uint8_t *bits, uint32_t stride, uint32_t r, uint32_t c)
{
    return (bits[(size_t)r * stride + (c >> 3)] >> (c & 7u)) & 1u;
}

static void set_bit(uint8_t *bits, uint32_t stride, uint32_t r, uint32_t c, int v)
{
    uint8_t *byte = &bits[(size_t)r * stride + (c >> 3)];
    uint8_t mask = (uint8_t)(1u << (c & 7u));
    if (v)
        *byte |= mask;
    else
        *byte &= (uint8_t)~mask;
}

/* Cache-blocked bit transpose; src is rows x cols, dst is cols x rows,
 * both packed row-major with the given byte strides. */
static void transpose_strided(const uint8_t *src, uint32_t src_stride,
                              uint8_t *dst, uint32_t dst_stride,
                              uint32_t rows, uint32_t cols)
{
    memset(dst, 0, (size_t)cols * dst_stride);
    enum { BLK = 64 };
    for (uint32_t r0 = 0; r0 < rows; r0 += BLK) {
        uint32_t r1 = r0 + BLK < rows ? r0 + BLK : rows;
        for (uint32_t c0 = 0; c0 < cols; c0 += BLK) {
            uint32_t c1 = c0 + BLK < cols ? c0 + BLK : cols;
            for (uint32_t r = r0; r < r1; r++)
                for (uint32_t c = c0; c < c1; c++)
                    if (get_bit(src, src_stride, r, c))
                        set_bit(dst, dst_stride, c, r, 1);
        }
    }
}

void bmtx_transpose(const uint8_t *src, uint8_t *dst, uint32_t rows, uint32_t cols)
{
    transpose_strided(src, (cols + 7u) / 8u, dst, (rows + 7u) / 8u, rows, cols);
}

bmtx_status bmtx_encode(const uint8_t *bits, uint32_t rows, uint32_t cols,
                        int transposed, uint32_t extra_stride, uint32_t tail_pad,
                        uint8_t **out, size_t *out_len)
{
    if (!bits || !out || !out_len)
        return BMTX_ERR_DIMENSION;
    if (rows == 0 || cols == 0 || rows > BMTX_MAX_DIM || cols > BMTX_MAX_DIM)
        return BMTX_ERR_DIMENSION;

    uint32_t stride = min_stride(rows, cols, transposed) + extra_stride;
    uint32_t srows = stored_rows_for(rows, cols, transposed);
    uint64_t data_len = (uint64_t)srows * stride;
    uint64_t total = BMTX_HEADER_SIZE + data_len + tail_pad;
    if (total > SIZE_MAX)
        return BMTX_ERR_DIMENSION;

    uint8_t *buf = calloc(1, (size_t)total);
    if (!buf)
        return BMTX_ERR_NOMEM;

    uint8_t *data = buf + BMTX_HEADER_SIZE;
    uint32_t tight = (cols + 7u) / 8u;
    if (transposed) {
        transpose_strided(bits, tight, data, stride, rows, cols);
    } else {
        for (uint32_t r = 0; r < rows; r++)
            memcpy(data + (size_t)r * stride, bits + (size_t)r * tight, tight);
    }

    buf[0] = BMTX_MAGIC0;
    buf[1] = BMTX_MAGIC1;
    buf[2] = BMTX_MAGIC2;
    buf[3] = BMTX_MAGIC3;
    buf[4] = BMTX_VERSION;
    buf[5] = transposed ? BMTX_FLAG_TRANSPOSED : 0;
    wr32(buf + 8, rows);
    wr32(buf + 12, cols);
    wr32(buf + 16, stride);
    wr32(buf + 20, tail_pad);
    wr32(buf + 24, bmtx_crc32(buf, 24));
    wr32(buf + 28, bmtx_crc32(data, (size_t)data_len));

    *out = buf;
    *out_len = (size_t)total;
    return BMTX_OK;
}

static bmtx_status decode_impl(const uint8_t *buf, size_t len, bmtx_result *res,
                               int validate)
{
    res->bits = NULL;
    res->bits_len = 0;
    if (validate) {
        bmtx_status st = bmtx_validate(buf, len, &res->meta);
        res->status = st;
        if (st != BMTX_OK)
            return st;
    } else {
        res->meta.rows = rd32(buf + 8);
        res->meta.cols = rd32(buf + 12);
        res->meta.row_stride = rd32(buf + 16);
        res->meta.tail_pad = rd32(buf + 20);
        res->meta.transposed = (uint8_t)(buf[5] & BMTX_FLAG_TRANSPOSED);
        res->status = BMTX_OK;
    }

    uint32_t rows = res->meta.rows, cols = res->meta.cols;
    uint32_t tight = (cols + 7u) / 8u;
    size_t out_len = (size_t)rows * tight;
    uint8_t *bits = malloc(out_len);
    if (!bits) {
        res->status = BMTX_ERR_NOMEM;
        return BMTX_ERR_NOMEM;
    }

    const uint8_t *data = buf + BMTX_HEADER_SIZE;
    uint32_t stride = res->meta.row_stride;
    if (res->meta.transposed) {
        transpose_strided(data, stride, bits, tight, res->meta.cols, rows);
    } else if (stride == tight) {
        memcpy(bits, data, out_len);
    } else {
        for (uint32_t r = 0; r < rows; r++)
            memcpy(bits + (size_t)r * tight, data + (size_t)r * stride, tight);
    }

    res->bits = bits;
    res->bits_len = out_len;
    return BMTX_OK;
}

bmtx_status bmtx_decode(const uint8_t *buf, size_t len, bmtx_result *res)
{
    return decode_impl(buf, len, res, 1);
}

bmtx_status bmtx_decode_unchecked(const uint8_t *buf, size_t len, bmtx_result *res)
{
    (void)len;
    return decode_impl(buf, len, res, 0);
}

void bmtx_result_free(bmtx_result *res)
{
    if (res) {
        free(res->bits);
        res->bits = NULL;
        res->bits_len = 0;
    }
}

/* ------------------------------------------------------------------ */
/* Concurrent batch execution. Work items are claimed through an atomic
 * index; every item runs in its own call frame with no shared mutable
 * state, so a failing matrix cannot corrupt neighbours or later batches. */

typedef struct {
    const uint8_t *const *bufs;
    const size_t *lens;
    bmtx_result *results;
    size_t n;
    size_t next;
    pthread_mutex_t lock;
} decode_job;

static void *decode_worker(void *arg)
{
    decode_job *job = arg;
    for (;;) {
        pthread_mutex_lock(&job->lock);
        size_t i = job->next++;
        pthread_mutex_unlock(&job->lock);
        if (i >= job->n)
            break;
        bmtx_decode(job->bufs[i], job->lens[i], &job->results[i]);
    }
    return NULL;
}

static unsigned clamp_threads(size_t n, unsigned nthreads)
{
    if (nthreads == 0)
        nthreads = 1;
    if (nthreads > 64)
        nthreads = 64;
    if ((size_t)nthreads > n && n > 0)
        nthreads = (unsigned)n;
    return nthreads;
}

void bmtx_batch_decode(const uint8_t *const *bufs, const size_t *lens,
                       bmtx_result *results, size_t n, unsigned nthreads)
{
    if (n == 0)
        return;
    nthreads = clamp_threads(n, nthreads);
    decode_job job = { bufs, lens, results, n, 0, PTHREAD_MUTEX_INITIALIZER };
    pthread_t tid[64];
    for (unsigned t = 0; t < nthreads; t++)
        if (pthread_create(&tid[t], NULL, decode_worker, &job) != 0) {
            nthreads = t;
            break;
        }
    if (nthreads == 0)
        decode_worker(&job);
    for (unsigned t = 0; t < nthreads; t++)
        pthread_join(tid[t], NULL);
    pthread_mutex_destroy(&job.lock);
}

typedef struct {
    const uint8_t *const *srcs;
    uint8_t *const *dsts;
    const uint32_t *rows;
    const uint32_t *cols;
    size_t n;
    size_t next;
    pthread_mutex_t lock;
} transpose_job;

static void *transpose_worker(void *arg)
{
    transpose_job *job = arg;
    for (;;) {
        pthread_mutex_lock(&job->lock);
        size_t i = job->next++;
        pthread_mutex_unlock(&job->lock);
        if (i >= job->n)
            break;
        bmtx_transpose(job->srcs[i], job->dsts[i], job->rows[i], job->cols[i]);
    }
    return NULL;
}

void bmtx_batch_transpose(const uint8_t *const *srcs, uint8_t *const *dsts,
                          const uint32_t *rows, const uint32_t *cols,
                          size_t n, unsigned nthreads)
{
    if (n == 0)
        return;
    nthreads = clamp_threads(n, nthreads);
    transpose_job job = { srcs, dsts, rows, cols, n, 0, PTHREAD_MUTEX_INITIALIZER };
    pthread_t tid[64];
    for (unsigned t = 0; t < nthreads; t++)
        if (pthread_create(&tid[t], NULL, transpose_worker, &job) != 0) {
            nthreads = t;
            break;
        }
    if (nthreads == 0)
        transpose_worker(&job);
    for (unsigned t = 0; t < nthreads; t++)
        pthread_join(tid[t], NULL);
    pthread_mutex_destroy(&job.lock);
}
