#ifndef BMTX_CRC32_H
#define BMTX_CRC32_H

#include <stddef.h>
#include <stdint.h>
#include <pthread.h>

/* Slice-by-8 CRC32 (IEEE 802.3 polynomial), tables built once per process. */

static uint32_t bmtx_crc_tables[8][256];
static pthread_once_t bmtx_crc_once = PTHREAD_ONCE_INIT;

static void bmtx_crc_init(void)
{
    for (uint32_t i = 0; i < 256; i++) {
        uint32_t c = i;
        for (int k = 0; k < 8; k++)
            c = (c & 1u) ? (0xEDB88320u ^ (c >> 1)) : (c >> 1);
        bmtx_crc_tables[0][i] = c;
    }
    for (int t = 1; t < 8; t++)
        for (uint32_t i = 0; i < 256; i++)
            bmtx_crc_tables[t][i] =
                (bmtx_crc_tables[t - 1][i] >> 8) ^ bmtx_crc_tables[0][bmtx_crc_tables[t - 1][i] & 0xFFu];
}

static inline uint32_t bmtx_crc32(const uint8_t *data, size_t len)
{
    pthread_once(&bmtx_crc_once, bmtx_crc_init);
    uint32_t crc = 0xFFFFFFFFu;
    while (len >= 8) {
        crc ^= (uint32_t)data[0] | ((uint32_t)data[1] << 8) |
               ((uint32_t)data[2] << 16) | ((uint32_t)data[3] << 24);
        uint32_t hi = (uint32_t)data[4] | ((uint32_t)data[5] << 8) |
                      ((uint32_t)data[6] << 16) | ((uint32_t)data[7] << 24);
        crc = bmtx_crc_tables[7][crc & 0xFFu] ^
              bmtx_crc_tables[6][(crc >> 8) & 0xFFu] ^
              bmtx_crc_tables[5][(crc >> 16) & 0xFFu] ^
              bmtx_crc_tables[4][(crc >> 24) & 0xFFu] ^
              bmtx_crc_tables[3][hi & 0xFFu] ^
              bmtx_crc_tables[2][(hi >> 8) & 0xFFu] ^
              bmtx_crc_tables[1][(hi >> 16) & 0xFFu] ^
              bmtx_crc_tables[0][(hi >> 24) & 0xFFu];
        data += 8;
        len -= 8;
    }
    while (len--)
        crc = bmtx_crc_tables[0][(crc ^ *data++) & 0xFFu] ^ (crc >> 8);
    return crc ^ 0xFFFFFFFFu;
}

#endif
