#include "dictionary/dictionary.hpp"
#include "internal.hpp"

#include <algorithm>
#include <array>
#include <cstring>
#include <fstream>
#include <limits>
#include <string>
#include <vector>

namespace dictenc {
namespace {

constexpr std::array<char, 8> kMagic = {'D', 'I', 'C', 'T', 'B', 'M', '0', '1'};
constexpr std::uint16_t kVersion = 1;
constexpr std::uint16_t kHeaderSize = 64;
constexpr std::uint64_t kFnvOffset = detail::kFnvOffset;
constexpr std::uint64_t kFnvPrime = detail::kFnvPrime;

constexpr std::size_t kHeaderCapacity = 16;
constexpr std::size_t kHeaderActive = 20;
constexpr std::size_t kHeaderNextId = 24;
constexpr std::size_t kHeaderBitmapWords = 32;
constexpr std::size_t kHeaderPayloadBytes = 40;
constexpr std::size_t kHeaderChecksum = 48;

std::uint64_t checksum_update(std::uint64_t hash, const void* data,
                              std::size_t size) {
    const auto* bytes = static_cast<const unsigned char*>(data);
    for (std::size_t index = 0; index < size; ++index) {
        hash ^= bytes[index];
        hash *= kFnvPrime;
    }
    return hash;
}

void put_u16(unsigned char* out, std::uint16_t value) {
    out[0] = static_cast<unsigned char>(value);
    out[1] = static_cast<unsigned char>(value >> 8);
}

void put_u32(unsigned char* out, std::uint32_t value) {
    for (int index = 0; index < 4; ++index) {
        out[index] = static_cast<unsigned char>(value >> (8 * index));
    }
}

void put_u64(unsigned char* out, std::uint64_t value) {
    for (int index = 0; index < 8; ++index) {
        out[index] = static_cast<unsigned char>(value >> (8 * index));
    }
}

std::uint16_t get_u16(const unsigned char* in) {
    return static_cast<std::uint16_t>(in[0]) |
           static_cast<std::uint16_t>(in[1]) << 8;
}

std::uint32_t get_u32(const unsigned char* in) {
    std::uint32_t value = 0;
    for (int index = 0; index < 4; ++index) {
        value |= static_cast<std::uint32_t>(in[index]) << (8 * index);
    }
    return value;
}

std::uint64_t get_u64(const unsigned char* in) {
    std::uint64_t value = 0;
    for (int index = 0; index < 8; ++index) {
        value |= static_cast<std::uint64_t>(in[index]) << (8 * index);
    }
    return value;
}

class BufferedOutput {
public:
    explicit BufferedOutput(const std::string& path) : stream_(path, std::ios::binary) {
        if (!stream_) {
            throw DictionaryError("cannot open snapshot for writing: " + path);
        }
        buffer_.reserve(kChunkSize);
    }

    void append(const void* data, std::size_t size) {
        const auto* bytes = static_cast<const unsigned char*>(data);
        while (size > 0) {
            const std::size_t room = kChunkSize - buffer_.size();
            const std::size_t take = std::min(size, room);
            buffer_.insert(buffer_.end(), bytes, bytes + take);
            bytes += take;
            size -= take;
            if (buffer_.size() == kChunkSize) {
                flush();
            }
        }
    }

    void flush() {
        if (!buffer_.empty()) {
            stream_.write(buffer_.data(),
                          static_cast<std::streamsize>(buffer_.size()));
            if (!stream_) {
                throw DictionaryError("failed while writing snapshot");
            }
            buffer_.clear();
        }
    }

    void patch(std::uint64_t offset, const void* data, std::size_t size) {
        flush();
        stream_.seekp(static_cast<std::streamoff>(offset));
        stream_.write(static_cast<const char*>(data),
                      static_cast<std::streamsize>(size));
        if (!stream_) {
            throw DictionaryError("failed to patch snapshot header");
        }
    }

    void close() {
        flush();
        stream_.close();
        if (!stream_) {
            throw DictionaryError("failed to close snapshot");
        }
    }

private:
    static constexpr std::size_t kChunkSize = 1U << 20U;
    std::ofstream stream_;
    std::vector<char> buffer_;
};

class BufferedInput {
public:
    BufferedInput(const std::string& path, bool verify_checksum)
        : stream_(path, std::ios::binary), verify_checksum_(verify_checksum) {
        if (!stream_) {
            throw DictionaryError("cannot open snapshot: " + path);
        }
        buffer_.resize(kChunkSize);
    }

    void read_exact(void* destination, std::size_t size) {
        auto* out = static_cast<unsigned char*>(destination);
        while (size > 0) {
            if (cursor_ == available_) {
                refill();
            }
            const std::size_t take = std::min(size, available_ - cursor_);
            std::memcpy(out, buffer_.data() + cursor_, take);
            if (verify_checksum_) {
                hash_ = checksum_update(hash_, buffer_.data() + cursor_, take);
            }
            cursor_ += take;
            out += take;
            size -= take;
            consumed_ += take;
        }
    }

    void discard(std::uint64_t size) {
        std::array<unsigned char, 4096> scratch{};
        while (size > 0) {
            const std::size_t take = static_cast<std::size_t>(
                std::min<std::uint64_t>(size, scratch.size()));
            read_exact(scratch.data(), take);
            size -= take;
        }
    }

    void skip_to(std::uint64_t offset) {
        if (cursor_ != available_) {
            throw DictionaryError("cannot seek a partially consumed snapshot");
        }
        stream_.clear();
        stream_.seekg(static_cast<std::streamoff>(offset), std::ios::beg);
        if (!stream_) {
            throw DictionaryError("cannot seek within snapshot");
        }
        available_ = 0;
        cursor_ = 0;
    }

    std::uint32_t read_u32() {
        unsigned char bytes[4];
        read_exact(bytes, sizeof(bytes));
        return get_u32(bytes);
    }

    std::uint64_t read_u64() {
        unsigned char bytes[8];
        read_exact(bytes, sizeof(bytes));
        return get_u64(bytes);
    }

    std::uint64_t checksum() const noexcept { return hash_; }
    std::uint64_t consumed() const noexcept { return consumed_; }
    void seed_checksum(std::uint64_t hash) noexcept { hash_ = hash; }
    bool verify_checksum() const noexcept { return verify_checksum_; }

private:
    void refill() {
        stream_.read(buffer_.data(), static_cast<std::streamsize>(buffer_.size()));
        const auto count = stream_.gcount();
        if (count <= 0) {
            throw DictionaryError("unexpected end of snapshot");
        }
        available_ = static_cast<std::size_t>(count);
        cursor_ = 0;
    }

    static constexpr std::size_t kChunkSize = 1U << 20U;
    std::ifstream stream_;
    std::vector<char> buffer_;
    std::size_t cursor_ = 0;
    std::size_t available_ = 0;
    bool verify_checksum_ = true;
    std::uint64_t hash_ = kFnvOffset;
    std::uint64_t consumed_ = 0;
};

std::uint64_t file_size(std::ifstream& stream) {
    stream.seekg(0, std::ios::end);
    const auto end = stream.tellg();
    if (end < 0) {
        throw DictionaryError("cannot determine snapshot size");
    }
    stream.seekg(0, std::ios::beg);
    return static_cast<std::uint64_t>(end);
}

}  // namespace

void Dictionary::save(const std::string& path) const {
    const ValidationReport validation = validate_consistency();
    if (!validation.consistent) {
        throw DictionaryError("refusing to save an inconsistent dictionary");
    }

    const std::uint64_t words = used_bitmap_words();
    std::uint64_t payload_bytes = words * sizeof(std::uint64_t) * 2ULL;
    for (Id id = 0; id < capacity_; ++id) {
        if (is_active(id)) {
            payload_bytes += 8ULL + entries_[id].length;
        }
    }

    std::array<unsigned char, kHeaderSize> header{};
    std::memcpy(header.data(), kMagic.data(), kMagic.size());
    put_u16(header.data() + 8, kVersion);
    put_u16(header.data() + 10, kHeaderSize);
    header[12] = static_cast<unsigned char>(consistency_mode_);
    put_u32(header.data() + kHeaderCapacity, capacity_);
    put_u32(header.data() + kHeaderActive,
            static_cast<std::uint32_t>(size_));
    put_u32(header.data() + kHeaderNextId, next_id_);
    put_u64(header.data() + kHeaderBitmapWords, words);
    put_u64(header.data() + kHeaderPayloadBytes, payload_bytes);

    std::uint64_t checksum = checksum_update(kFnvOffset, header.data(),
                                             header.size());
    BufferedOutput output(path);
    output.append(header.data(), header.size());

    for (const auto* bitmap : {&insertion_bitmap_, &deletion_bitmap_}) {
        for (std::uint64_t word : *bitmap) {
            unsigned char encoded[8];
            put_u64(encoded, word);
            checksum = checksum_update(checksum, encoded, sizeof(encoded));
            output.append(encoded, sizeof(encoded));
        }
    }

    for (Id id = 0; id < capacity_; ++id) {
        if (!is_active(id)) {
            continue;
        }
        const Entry& entry = entries_[id];
        unsigned char record_header[8];
        put_u32(record_header, id);
        put_u32(record_header + 4, entry.length);
        checksum = checksum_update(checksum, record_header,
                                   sizeof(record_header));
        output.append(record_header, sizeof(record_header));
        const char* key = key_arena_.data() + entry.offset;
        checksum = checksum_update(checksum, key, entry.length);
        output.append(key, entry.length);
    }

    unsigned char encoded_checksum[8];
    put_u64(encoded_checksum, checksum);
    output.patch(kHeaderChecksum, encoded_checksum, sizeof(encoded_checksum));
    output.close();
}

Dictionary Dictionary::load(const std::string& path,
                            const LoadOptions& options) {
    std::ifstream file(path, std::ios::binary);
    if (!file) {
        throw DictionaryError("cannot open snapshot: " + path);
    }
    const std::uint64_t total_size = file_size(file);
    if (total_size < kHeaderSize) {
        throw DictionaryError("snapshot is smaller than its header");
    }

    std::array<unsigned char, kHeaderSize> header{};
    file.read(reinterpret_cast<char*>(header.data()), header.size());
    if (static_cast<std::size_t>(file.gcount()) != header.size()) {
        throw DictionaryError("truncated snapshot header");
    }
    if (!std::equal(kMagic.begin(), kMagic.end(), header.begin())) {
        throw DictionaryError("invalid snapshot magic");
    }
    if (get_u16(header.data() + 8) != kVersion ||
        get_u16(header.data() + 10) != kHeaderSize) {
        throw DictionaryError("unsupported snapshot version");
    }
    if (header[12] > static_cast<unsigned char>(ConsistencyMode::Repair)) {
        throw DictionaryError("invalid consistency mode in snapshot");
    }

    const std::uint32_t capacity = get_u32(header.data() + kHeaderCapacity);
    const std::uint32_t stored_active = get_u32(header.data() + kHeaderActive);
    const std::uint32_t stored_next_id = get_u32(header.data() + kHeaderNextId);
    const std::uint64_t words = get_u64(header.data() + kHeaderBitmapWords);
    const std::uint64_t payload_bytes =
        get_u64(header.data() + kHeaderPayloadBytes);
    const std::uint64_t stored_checksum =
        get_u64(header.data() + kHeaderChecksum);
    const std::uint64_t expected_words =
        (static_cast<std::uint64_t>(capacity) + 63) / 64;

    if (capacity >= UINT32_MAX) {
        throw DictionaryError("dictionary capacity is too large");
    }
    if (words != expected_words) {
        throw DictionaryError("bitmap word count does not match capacity");
    }
    if (stored_active > capacity) {
        throw DictionaryError("active entry count exceeds capacity");
    }
    if (payload_bytes != total_size - kHeaderSize) {
        throw DictionaryError("snapshot payload length mismatch");
    }
    const std::uint64_t bitmap_bytes = words * sizeof(std::uint64_t) * 2ULL;
    const std::uint64_t record_headers =
        static_cast<std::uint64_t>(stored_active) * 8ULL;
    if (bitmap_bytes > payload_bytes ||
        record_headers > payload_bytes - bitmap_bytes) {
        throw DictionaryError("snapshot payload is too small");
    }
    const std::uint64_t max_key_bytes =
        payload_bytes - bitmap_bytes - record_headers;

    Dictionary dictionary(capacity, options.max_memory_bytes);
    dictionary.consistency_mode_ = options.mode;

    std::array<unsigned char, kHeaderSize> header_without_checksum = header;
    std::fill(header_without_checksum.begin() + kHeaderChecksum,
              header_without_checksum.begin() + kHeaderChecksum + 8, 0);
    const std::uint64_t header_hash =
        checksum_update(kFnvOffset, header_without_checksum.data(),
                        header_without_checksum.size());

    BufferedInput input(path, options.verify_checksum);
    input.skip_to(kHeaderSize);
    input.seed_checksum(header_hash);

    for (std::uint64_t index = 0; index < words; ++index) {
        dictionary.insertion_bitmap_[index] = input.read_u64();
    }
    for (std::uint64_t index = 0; index < words; ++index) {
        dictionary.deletion_bitmap_[index] = input.read_u64();
    }

    if (words != 0 && (capacity & 63U) != 0) {
        const unsigned used = capacity & 63U;
        const std::uint64_t valid_mask = (std::uint64_t{1} << used) - 1U;
        const std::uint64_t insertion_tail =
            dictionary.insertion_bitmap_.back() & ~valid_mask;
        const std::uint64_t deletion_tail =
            dictionary.deletion_bitmap_.back() & ~valid_mask;
        if (insertion_tail != 0 || deletion_tail != 0) {
            if (options.mode == ConsistencyMode::Strict) {
                throw DictionaryError("bitmap contains bits beyond capacity");
            }
            dictionary.insertion_bitmap_.back() &= valid_mask;
            dictionary.deletion_bitmap_.back() &= valid_mask;
        }
    }

    const std::uint64_t estimated_hash_bytes =
        static_cast<std::uint64_t>(
            detail::bucket_count_for(
                std::max<std::size_t>(stored_active, 1))) *
        sizeof(std::uint32_t);
    if (dictionary.memory_usage().total() + estimated_hash_bytes +
            max_key_bytes >
        options.max_memory_bytes) {
        throw DictionaryError("snapshot exceeds memory limit while loading");
    }
    if (max_key_bytes != 0) {
        dictionary.key_arena_.reserve(
            static_cast<std::size_t>(max_key_bytes));
    }

    ValidationReport repair;
    for (std::uint32_t record = 0; record < stored_active; ++record) {
        const Id id = input.read_u32();
        const std::uint32_t length = input.read_u32();
        if (id >= capacity || length > max_key_bytes) {
            throw DictionaryError("record identifier or length is invalid");
        }
        if (dictionary.entries_[id].length != UINT32_MAX) {
            throw DictionaryError("duplicate dictionary record");
        }

        const bool inserted = dictionary.is_inserted(id);
        const bool deleted = dictionary.is_deleted(id);
        if (!deleted && !inserted) {
            ++repair.dangling_records;
            if (options.mode == ConsistencyMode::Strict) {
                throw DictionaryError("record has no insertion bit");
            }
            dictionary.set_bit(dictionary.insertion_bitmap_, id);
        }
        if (deleted) {
            ++repair.dangling_records;
            if (options.mode == ConsistencyMode::Strict) {
                throw DictionaryError("deleted identifier has a live record");
            }
            input.discard(length);
            continue;
        }

        const std::uint64_t offset = dictionary.key_arena_.size();
        dictionary.key_arena_.resize(offset + length);
        input.read_exact(dictionary.key_arena_.data() + offset, length);
        const std::string_view key(dictionary.key_arena_.data() + offset,
                                   length);
        dictionary.entries_[id].offset = offset;
        dictionary.entries_[id].length = length;
        dictionary.entries_[id].hash = detail::hash_key(key);
    }

    if (input.consumed() != payload_bytes) {
        throw DictionaryError("snapshot has trailing or missing payload data");
    }
    if (options.verify_checksum && input.checksum() != stored_checksum) {
        throw DictionaryError("snapshot checksum mismatch");
    }

    std::uint64_t active_count = 0;
    std::uint64_t highest_id = 0;
    bool has_bits = false;
    for (Id id = 0; id < capacity; ++id) {
        const bool inserted = dictionary.is_inserted(id);
        const bool deleted = dictionary.is_deleted(id);
        if (inserted || deleted) {
            highest_id = id;
            has_bits = true;
        }
        if (inserted && deleted) {
            ++repair.overlap;
            if (options.mode == ConsistencyMode::Strict) {
                throw DictionaryError("insertion and deletion bitmaps overlap");
            }
            dictionary.clear_bit(dictionary.insertion_bitmap_, id);
        }
        const bool active = dictionary.is_inserted(id) &&
                            !dictionary.is_deleted(id);
        if (active) {
            if (dictionary.entries_[id].length == UINT32_MAX) {
                ++repair.missing_records;
                if (options.mode == ConsistencyMode::Strict) {
                    throw DictionaryError("active identifier has no record");
                }
                dictionary.clear_bit(dictionary.insertion_bitmap_, id);
            } else {
                ++active_count;
            }
        } else if (dictionary.entries_[id].length != UINT32_MAX) {
            ++repair.dangling_records;
            if (options.mode == ConsistencyMode::Strict) {
                throw DictionaryError("inactive identifier owns a record");
            }
            dictionary.clear_entry(id);
        }
    }

    if (options.mode == ConsistencyMode::Strict &&
        active_count != stored_active) {
        throw DictionaryError("active count does not match snapshot header");
    }

    std::uint64_t minimum_next_id = active_count;
    if (has_bits) {
        minimum_next_id = std::max<std::uint64_t>(minimum_next_id,
                                                   highest_id + 1ULL);
    }
    minimum_next_id =
        std::max<std::uint64_t>(minimum_next_id, stored_next_id);
    if (minimum_next_id > capacity) {
        if (options.mode == ConsistencyMode::Strict) {
            throw DictionaryError("next identifier exceeds capacity");
        }
        minimum_next_id = capacity;
    }
    if (options.mode == ConsistencyMode::Strict &&
        minimum_next_id > stored_next_id && stored_next_id != capacity) {
        throw DictionaryError("next identifier would allow tombstone reuse");
    }
    dictionary.next_id_ = static_cast<Id>(minimum_next_id);
    dictionary.size_ = static_cast<std::size_t>(active_count);
    dictionary.rebuild_index_from_records();

    const ValidationReport final_report = dictionary.validate_consistency();
    if (!final_report.consistent) {
        throw DictionaryError("snapshot records cannot form a consistent index");
    }
    repair.index_mismatches = final_report.index_mismatches;
    repair.consistent = true;
    repair.insertion_only = final_report.insertion_only;
    repair.deletion_only = final_report.deletion_only;
    dictionary.last_load_repair_ = repair;
    return dictionary;
}

}  // namespace dictenc
