#ifndef BMTX_H
#define BMTX_H

#include <stddef.h>
#include <stdint.h>

/*
 * BMTX: binary matrix container with joint validation of
 * row stride, transpose flag and tail padding.
 *
 * Container layout (little-endian):
 *   offset  size  field
 *   0       4     magic "BMX1"
 *   4       1     format version (= BMTX_VERSION)
 *   5       1     flags, bit0 = BMTX_FLAG_TRANSPOSED (column-major storage)
 *   6       2     reserved, must be zero
 *   8       4     rows (logical matrix rows)
 *   12      4     cols (logical matrix cols)
 *   16      4     row_stride: bytes per stored row
 *   20      4     tail_pad: padding bytes appended after the data region
 *   24      4     header_crc: CRC32 of bytes [0, 24)
 *   28      4     data_crc: CRC32 of the data region
 *   32      ..    data region: stored_rows * row_stride bytes
 *   ..      ..    tail padding: tail_pad bytes, all zero
 *
 * stored_rows      = transposed ? cols : rows
 * stored_bits/row  = transposed ? rows : cols
 * min row_stride   = ceil(stored_bits_per_row / 8)
 */

#define BMTX_VERSION 1u
#define BMTX_FLAG_TRANSPOSED 0x1u
#define BMTX_HEADER_SIZE 32u
#define BMTX_MAX_DIM (1u << 22)

typedef enum {
    BMTX_OK = 0,
    BMTX_ERR_TRUNCATED,       /* buffer shorter than the header */
    BMTX_ERR_MAGIC,           /* bad magic bytes */
    BMTX_ERR_VERSION,         /* unsupported version */
    BMTX_ERR_RESERVED,        /* reserved bytes not zero */
    BMTX_ERR_HEADER_CRC,      /* header checksum mismatch */
    BMTX_ERR_DIMENSION,       /* zero / oversized dimensions */
    BMTX_ERR_STRIDE_SMALL,    /* stride too small for any layout */
    BMTX_ERR_LAYOUT_CONFLICT, /* stride/length/flag describe opposite layouts */
    BMTX_ERR_SIZE_MISMATCH,   /* buffer length inconsistent with header */
    BMTX_ERR_PADDING_NONZERO, /* tail padding bytes not zero */
    BMTX_ERR_DATA_CRC,        /* data checksum mismatch */
    BMTX_ERR_NOMEM            /* allocation failure */
} bmtx_status;

typedef struct {
    uint32_t rows;
    uint32_t cols;
    uint32_t row_stride;
    uint32_t tail_pad;
    uint8_t  transposed;
} bmtx_meta;

typedef struct {
    bmtx_status status;
    bmtx_meta   meta;
    uint8_t    *bits;     /* decoded bits, packed row-major, ceil(cols/8) per row */
    size_t      bits_len; /* bytes in bits */
} bmtx_result;

const char *bmtx_status_str(bmtx_status st);

/* Encode packed row-major bits (ceil(cols/8) bytes per row) into a container.
 * extra_stride: additional slack bytes per stored row. tail_pad: zero padding
 * bytes appended after the data region. Caller frees *out. */
bmtx_status bmtx_encode(const uint8_t *bits, uint32_t rows, uint32_t cols,
                        int transposed, uint32_t extra_stride, uint32_t tail_pad,
                        uint8_t **out, size_t *out_len);

/* Joint validation of header, row stride, transpose flag and tail padding. */
bmtx_status bmtx_validate(const uint8_t *buf, size_t len, bmtx_meta *meta);

/* Validate and decode into res->bits (packed row-major, tight stride). */
bmtx_status bmtx_decode(const uint8_t *buf, size_t len, bmtx_result *res);

/* Unchecked decode for trusted data: parses the header and unpacks without
 * joint validation. Used as the throughput baseline; callers must guarantee
 * the container is well-formed. */
bmtx_status bmtx_decode_unchecked(const uint8_t *buf, size_t len, bmtx_result *res);

void bmtx_result_free(bmtx_result *res);

/* Concurrent batch decode. Each item is isolated: a corrupt container only
 * affects its own result slot, never its neighbours or later batches. */
void bmtx_batch_decode(const uint8_t *const *bufs, const size_t *lens,
                       bmtx_result *results, size_t n, unsigned nthreads);

/* Transpose a packed bit matrix (rows x cols) into (cols x rows). */
void bmtx_transpose(const uint8_t *src, uint8_t *dst, uint32_t rows, uint32_t cols);

/* Concurrent batch transpose. srcs[i] is rows[i] x cols[i], dsts[i] must
 * have room for cols[i] x rows[i] packed bits. */
void bmtx_batch_transpose(const uint8_t *const *srcs, uint8_t *const *dsts,
                          const uint32_t *rows, const uint32_t *cols,
                          size_t n, unsigned nthreads);

#endif
