#pragma once

#include <cstddef>
#include <cstdint>
#include <optional>
#include <stdexcept>
#include <string>
#include <string_view>
#include <vector>

namespace dictenc {

using Id = std::uint32_t;
inline constexpr Id kInvalidId = UINT32_MAX;
inline constexpr std::size_t kDefaultMemoryLimit = 512ULL * 1024ULL * 1024ULL;

enum class ConsistencyMode : std::uint8_t {
    Strict = 0,
    Repair = 1,
};

const char* to_string(ConsistencyMode mode);
ConsistencyMode parse_consistency_mode(std::string_view value);

class DictionaryError : public std::runtime_error {
public:
    using std::runtime_error::runtime_error;
};

struct LoadOptions {
    ConsistencyMode mode = ConsistencyMode::Strict;
    std::size_t max_memory_bytes = kDefaultMemoryLimit;
    bool verify_checksum = true;
};

struct ValidationReport {
    bool consistent = true;
    std::uint64_t insertion_only = 0;
    std::uint64_t deletion_only = 0;
    std::uint64_t overlap = 0;
    std::uint64_t missing_records = 0;
    std::uint64_t dangling_records = 0;
    std::uint64_t index_mismatches = 0;
};

struct MemoryUsage {
    std::uint64_t bitmap_bytes = 0;
    std::uint64_t entry_bytes = 0;
    std::uint64_t hash_bytes = 0;
    std::uint64_t key_bytes = 0;
    std::uint64_t total() const;
};

class Dictionary {
public:
    explicit Dictionary(std::uint32_t capacity,
                        std::size_t max_memory_bytes = kDefaultMemoryLimit);

    Dictionary(const Dictionary& other);
    Dictionary& operator=(const Dictionary& other);
    Dictionary(Dictionary&& other) noexcept;
    Dictionary& operator=(Dictionary&& other) noexcept;
    ~Dictionary();

    static Dictionary load(const std::string& path, const LoadOptions& options = {});
    void save(const std::string& path) const;

    bool insert(std::string_view key, Id* assigned_id = nullptr);
    bool erase(std::string_view key);

    std::optional<Id> find_id(std::string_view key) const;
    std::optional<std::string_view> find(std::string_view key) const;
    std::optional<std::string_view> decode(Id id) const;
    bool decode(Id id, std::string_view& value) const;

    bool is_in_range(Id id) const noexcept;
    bool is_inserted(Id id) const noexcept;
    bool is_deleted(Id id) const noexcept;
    bool is_active(Id id) const noexcept;

    ValidationReport validate_consistency() const;
    MemoryUsage memory_usage() const;

    std::uint32_t capacity() const noexcept { return capacity_; }
    std::size_t size() const noexcept { return size_; }
    std::size_t max_memory_bytes() const noexcept { return max_memory_bytes_; }
    ConsistencyMode consistency_mode() const noexcept { return consistency_mode_; }
    void set_consistency_mode(ConsistencyMode mode) noexcept {
        consistency_mode_ = mode;
    }
    const ValidationReport& last_load_repair() const noexcept { return last_load_repair_; }

private:
    struct Entry {
        std::uint64_t offset = 0;
        std::uint32_t length = UINT32_MAX;
        std::uint32_t hash = 0;
    };

    static constexpr std::uint32_t kBucketEmpty = 0;
    static constexpr std::uint32_t kBucketTombstone = UINT32_MAX;

    void initialize_storage();
    void ensure_memory_for_fixed_storage() const;
    void check_hash_growth(std::size_t target_buckets) const;
    void allocate_buckets(std::size_t bucket_count);
    void rehash(std::size_t new_bucket_count);
    void maybe_compact_hash();
    void place_bucket(Id id);
    std::optional<Id> lookup_id(std::string_view key, std::uint32_t hash) const;
    bool set_bit(std::vector<std::uint64_t>& bitmap, Id id) noexcept;
    bool clear_bit(std::vector<std::uint64_t>& bitmap, Id id) noexcept;
    bool test_bit(const std::vector<std::uint64_t>& bitmap, Id id) const noexcept;
    std::uint64_t used_bitmap_words() const noexcept;
    void clear_entry(Id id) noexcept;
    void reset_after_load();
    void rebuild_index_from_records();

    std::uint32_t capacity_ = 0;
    std::size_t max_memory_bytes_ = kDefaultMemoryLimit;
    std::size_t size_ = 0;
    std::size_t tombstone_count_ = 0;
    Id next_id_ = 0;
    ConsistencyMode consistency_mode_ = ConsistencyMode::Strict;
    ValidationReport last_load_repair_;

    std::vector<std::uint64_t> insertion_bitmap_;
    std::vector<std::uint64_t> deletion_bitmap_;
    std::vector<Entry> entries_;
    std::vector<std::uint32_t> buckets_;
    std::vector<char> key_arena_;
};

}  // namespace dictenc
