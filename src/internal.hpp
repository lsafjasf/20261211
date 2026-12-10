#pragma once

#include <cstddef>
#include <cstdint>
#include <limits>
#include <stdexcept>
#include <string_view>

namespace dictenc::detail {

inline constexpr std::uint64_t kFnvOffset = 1469598103934665603ULL;
inline constexpr std::uint64_t kFnvPrime = 1099511628211ULL;

inline std::uint32_t hash_key(std::string_view key) {
    std::uint64_t hash = kFnvOffset;
    for (unsigned char byte : key) {
        hash ^= byte;
        hash *= kFnvPrime;
    }
    hash ^= hash >> 33;
    hash *= 0xff51afd7ed558ccdULL;
    hash ^= hash >> 33;
    return static_cast<std::uint32_t>(hash ^ (hash >> 32));
}

inline std::size_t bucket_count_for(std::size_t entries) {
    std::size_t buckets = 8;
    while (entries > (buckets / 4) * 3) {
        if (buckets > std::numeric_limits<std::size_t>::max() / 2) {
            throw std::runtime_error("hash table size overflow");
        }
        buckets *= 2;
    }
    return buckets;
}

}  // namespace dictenc::detail
