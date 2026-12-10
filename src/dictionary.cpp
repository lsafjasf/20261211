#include "dictionary/dictionary.hpp"
#include "internal.hpp"

#include <algorithm>
#include <cstring>
#include <limits>
#include <utility>

namespace dictenc {
namespace {

std::uint64_t bitmap_bytes_for(std::uint32_t capacity) {
    const std::uint64_t words = (static_cast<std::uint64_t>(capacity) + 63) / 64;
    return words * sizeof(std::uint64_t);
}

}  // namespace

const char* to_string(ConsistencyMode mode) {
    switch (mode) {
        case ConsistencyMode::Strict:
            return "strict";
        case ConsistencyMode::Repair:
            return "repair";
    }
    return "unknown";
}

ConsistencyMode parse_consistency_mode(std::string_view value) {
    if (value == "strict") {
        return ConsistencyMode::Strict;
    }
    if (value == "repair") {
        return ConsistencyMode::Repair;
    }
    throw DictionaryError("unknown consistency mode: " + std::string(value));
}

std::uint64_t MemoryUsage::total() const {
    return bitmap_bytes + entry_bytes + hash_bytes + key_bytes;
}

Dictionary::Dictionary(std::uint32_t capacity, std::size_t max_memory_bytes)
    : capacity_(capacity), max_memory_bytes_(max_memory_bytes) {
    if (capacity == UINT32_MAX) {
        throw DictionaryError("dictionary capacity is too large");
    }
    initialize_storage();
}

Dictionary::Dictionary(const Dictionary& other) = default;
Dictionary& Dictionary::operator=(const Dictionary& other) = default;
Dictionary::Dictionary(Dictionary&& other) noexcept = default;
Dictionary& Dictionary::operator=(Dictionary&& other) noexcept = default;
Dictionary::~Dictionary() = default;

void Dictionary::initialize_storage() {
    ensure_memory_for_fixed_storage();
    const std::size_t words =
        (static_cast<std::size_t>(capacity_) + 63U) / 64U;
    insertion_bitmap_.assign(words, 0);
    deletion_bitmap_.assign(words, 0);
    entries_.assign(capacity_, Entry{});
}

void Dictionary::ensure_memory_for_fixed_storage() const {
    const std::uint64_t bitmap_bytes =
        2ULL * bitmap_bytes_for(capacity_);
    const std::uint64_t entry_bytes =
        static_cast<std::uint64_t>(capacity_) * sizeof(Entry);
    if (bitmap_bytes + entry_bytes > max_memory_bytes_) {
        throw DictionaryError("dictionary capacity exceeds memory limit");
    }
}

std::uint64_t Dictionary::used_bitmap_words() const noexcept {
    return static_cast<std::uint64_t>(insertion_bitmap_.size());
}

bool Dictionary::set_bit(std::vector<std::uint64_t>& bitmap, Id id) noexcept {
    if (id >= capacity_ || bitmap.empty()) {
        return false;
    }
    bitmap[id >> 6] |= (std::uint64_t{1} << (id & 63U));
    return true;
}

bool Dictionary::clear_bit(std::vector<std::uint64_t>& bitmap, Id id) noexcept {
    if (id >= capacity_ || bitmap.empty()) {
        return false;
    }
    bitmap[id >> 6] &= ~(std::uint64_t{1} << (id & 63U));
    return true;
}

bool Dictionary::test_bit(const std::vector<std::uint64_t>& bitmap,
                          Id id) const noexcept {
    return id < capacity_ && !bitmap.empty() &&
           (bitmap[id >> 6] & (std::uint64_t{1} << (id & 63U))) != 0;
}

bool Dictionary::is_in_range(Id id) const noexcept {
    return id < capacity_;
}

bool Dictionary::is_inserted(Id id) const noexcept {
    return test_bit(insertion_bitmap_, id);
}

bool Dictionary::is_deleted(Id id) const noexcept {
    return test_bit(deletion_bitmap_, id);
}

bool Dictionary::is_active(Id id) const noexcept {
    return is_in_range(id) && is_inserted(id) && !is_deleted(id);
}

void Dictionary::check_hash_growth(std::size_t target_buckets) const {
    const std::uint64_t current_hash_bytes =
        static_cast<std::uint64_t>(buckets_.capacity()) *
        sizeof(std::uint32_t);
    const std::uint64_t target_hash_bytes =
        static_cast<std::uint64_t>(target_buckets) * sizeof(std::uint32_t);
    const std::uint64_t other_bytes = memory_usage().total() - current_hash_bytes;
    if (other_bytes + current_hash_bytes + target_hash_bytes >
        max_memory_bytes_) {
        throw DictionaryError("hash index would exceed memory limit");
    }
}

void Dictionary::allocate_buckets(std::size_t bucket_count) {
    check_hash_growth(bucket_count);
    buckets_.assign(bucket_count, kBucketEmpty);
    tombstone_count_ = 0;
}

void Dictionary::place_bucket(Id id) {
    const std::size_t mask = buckets_.size() - 1;
    std::size_t slot = static_cast<std::size_t>(entries_[id].hash) & mask;
    std::size_t tombstone = buckets_.size();
    for (std::size_t probes = 0; probes < buckets_.size(); ++probes) {
        const std::uint32_t value = buckets_[slot];
        if (value == kBucketEmpty) {
            const std::size_t target =
                tombstone == buckets_.size() ? slot : tombstone;
            buckets_[target] = id + 1U;
            if (tombstone != buckets_.size()) {
                --tombstone_count_;
            }
            return;
        }
        if (value == kBucketTombstone && tombstone == buckets_.size()) {
            tombstone = slot;
        }
        slot = (slot + 1U) & mask;
    }
    if (tombstone != buckets_.size()) {
        buckets_[tombstone] = id + 1U;
        --tombstone_count_;
        return;
    }
    throw DictionaryError("hash table is full");
}

void Dictionary::rehash(std::size_t new_bucket_count) {
    check_hash_growth(new_bucket_count);
    std::vector<std::uint32_t> replacement(new_bucket_count, kBucketEmpty);
    const std::size_t mask = new_bucket_count - 1;
    for (Id id = 0; id < capacity_; ++id) {
        if (!is_active(id)) {
            continue;
        }
        std::size_t slot = static_cast<std::size_t>(entries_[id].hash) & mask;
        while (replacement[slot] != kBucketEmpty) {
            slot = (slot + 1U) & mask;
        }
        replacement[slot] = id + 1U;
    }
    buckets_.swap(replacement);
    tombstone_count_ = 0;
}

void Dictionary::maybe_compact_hash() {
    if (buckets_.empty()) {
        return;
    }
    if (tombstone_count_ > buckets_.size() / 4U &&
        size_ < buckets_.size() / 2U) {
        rehash(detail::bucket_count_for(std::max<std::size_t>(size_, 1)));
    }
}

void Dictionary::clear_entry(Id id) noexcept {
    if (id < capacity_) {
        entries_[id] = Entry{};
    }
}

std::optional<Id> Dictionary::lookup_id(std::string_view key,
                                        std::uint32_t hash) const {
    if (buckets_.empty()) {
        return std::nullopt;
    }
    const std::size_t mask = buckets_.size() - 1;
    std::size_t slot = static_cast<std::size_t>(hash) & mask;
    for (std::size_t probes = 0; probes < buckets_.size(); ++probes) {
        const std::uint32_t bucket = buckets_[slot];
        if (bucket == kBucketEmpty) {
            return std::nullopt;
        }
        if (bucket != kBucketTombstone) {
            const Id id = bucket - 1U;
            const Entry& entry = entries_[id];
            if (entry.length != UINT32_MAX && entry.hash == hash &&
                entry.offset + entry.length <= key_arena_.size() &&
                std::string_view(key_arena_.data() + entry.offset,
                                 entry.length) == key) {
                return id;
            }
        }
        slot = (slot + 1U) & mask;
    }
    return std::nullopt;
}

bool Dictionary::insert(std::string_view key, Id* assigned_id) {
    if (key.size() > UINT32_MAX) {
        return false;
    }
    const std::uint32_t hash = detail::hash_key(key);
    if (const auto existing = lookup_id(key, hash); existing.has_value() &&
                                                   is_active(*existing)) {
        if (assigned_id != nullptr) {
            *assigned_id = *existing;
        }
        return true;
    }
    if (next_id_ >= capacity_) {
        return false;
    }

    const Id id = next_id_;
    const std::size_t required_buckets =
        detail::bucket_count_for(
            std::max<std::size_t>(size_ + tombstone_count_ + 1, 1));
    if (buckets_.empty() || required_buckets > buckets_.size()) {
        rehash(required_buckets);
    }

    const std::size_t required_arena = key_arena_.size() + key.size();
    if (required_arena > key_arena_.capacity()) {
        std::size_t new_capacity =
            std::max<std::size_t>(required_arena, key_arena_.capacity() * 2U);
        if (new_capacity < 64) {
            new_capacity = 64;
        }
        const std::uint64_t base_bytes =
            memory_usage().total() - key_arena_.capacity();
        if (base_bytes + key_arena_.capacity() + new_capacity >
            max_memory_bytes_) {
            throw DictionaryError("key store would exceed memory limit");
        }
        key_arena_.reserve(new_capacity);
    }

    const std::uint64_t offset = key_arena_.size();
    key_arena_.insert(key_arena_.end(), key.begin(), key.end());
    entries_[id].offset = offset;
    entries_[id].length = static_cast<std::uint32_t>(key.size());
    entries_[id].hash = hash;
    set_bit(insertion_bitmap_, id);
    ++size_;
    ++next_id_;
    place_bucket(id);
    if (assigned_id != nullptr) {
        *assigned_id = id;
    }
    return true;
}

bool Dictionary::erase(std::string_view key) {
    const std::uint32_t hash = detail::hash_key(key);
    const auto id = lookup_id(key, hash);
    if (!id.has_value() || !is_active(*id)) {
        return false;
    }

    const std::size_t mask = buckets_.size() - 1;
    std::size_t slot = static_cast<std::size_t>(hash) & mask;
    for (std::size_t probes = 0; probes < buckets_.size(); ++probes) {
        const std::uint32_t bucket = buckets_[slot];
        if (bucket == kBucketEmpty) {
            break;
        }
        if (bucket == *id + 1U) {
            buckets_[slot] = kBucketTombstone;
            ++tombstone_count_;
            break;
        }
        slot = (slot + 1U) & mask;
    }

    clear_bit(insertion_bitmap_, *id);
    set_bit(deletion_bitmap_, *id);
    clear_entry(*id);
    --size_;
    maybe_compact_hash();
    return true;
}

std::optional<Id> Dictionary::find_id(std::string_view key) const {
    const auto id = lookup_id(key, detail::hash_key(key));
    if (!id.has_value() || !is_active(*id)) {
        return std::nullopt;
    }
    return id;
}

std::optional<std::string_view> Dictionary::find(std::string_view key) const {
    const auto id = find_id(key);
    if (!id.has_value()) {
        return std::nullopt;
    }
    return decode(*id);
}

std::optional<std::string_view> Dictionary::decode(Id id) const {
    if (!is_active(id)) {
        return std::nullopt;
    }
    const Entry& entry = entries_[id];
    if (entry.length == UINT32_MAX ||
        entry.offset > key_arena_.size() ||
        entry.length > key_arena_.size() - entry.offset) {
        return std::nullopt;
    }
    return std::string_view(key_arena_.data() + entry.offset, entry.length);
}

bool Dictionary::decode(Id id, std::string_view& value) const {
    const auto decoded = decode(id);
    if (!decoded.has_value()) {
        return false;
    }
    value = *decoded;
    return true;
}

ValidationReport Dictionary::validate_consistency() const {
    ValidationReport report;
    std::uint64_t active_count = 0;
    for (Id id = 0; id < capacity_; ++id) {
        const bool inserted = is_inserted(id);
        const bool deleted = is_deleted(id);
        if (inserted && deleted) {
            ++report.overlap;
        } else if (inserted) {
            ++report.insertion_only;
        } else if (deleted) {
            ++report.deletion_only;
        }

        const bool active = inserted && !deleted;
        const Entry& entry = entries_[id];
        if (active) {
            ++active_count;
            if (entry.length == UINT32_MAX ||
                entry.offset > key_arena_.size() ||
                entry.length > key_arena_.size() - entry.offset) {
                ++report.missing_records;
                continue;
            }
            const std::string_view stored(key_arena_.data() + entry.offset,
                                          entry.length);
            const auto indexed = lookup_id(stored, entry.hash);
            if (!indexed.has_value() || *indexed != id) {
                ++report.index_mismatches;
            }
        } else if (entry.length != UINT32_MAX) {
            ++report.dangling_records;
        }
    }
    if (active_count != size_) {
        ++report.index_mismatches;
    }
    report.consistent = report.overlap == 0 && report.missing_records == 0 &&
                        report.dangling_records == 0 &&
                        report.index_mismatches == 0;
    return report;
}

MemoryUsage Dictionary::memory_usage() const {
    MemoryUsage usage;
    usage.bitmap_bytes =
        static_cast<std::uint64_t>(insertion_bitmap_.capacity()) *
            sizeof(std::uint64_t) +
        static_cast<std::uint64_t>(deletion_bitmap_.capacity()) *
            sizeof(std::uint64_t);
    usage.entry_bytes =
        static_cast<std::uint64_t>(entries_.capacity()) * sizeof(Entry);
    usage.hash_bytes =
        static_cast<std::uint64_t>(buckets_.capacity()) * sizeof(std::uint32_t);
    usage.key_bytes = static_cast<std::uint64_t>(key_arena_.capacity());
    return usage;
}

void Dictionary::reset_after_load() {
    size_ = 0;
    tombstone_count_ = 0;
    next_id_ = 0;
}

void Dictionary::rebuild_index_from_records() {
    buckets_.clear();
    tombstone_count_ = 0;
    allocate_buckets(
        detail::bucket_count_for(std::max<std::size_t>(size_, 1)));
    for (Id id = 0; id < capacity_; ++id) {
        if (is_active(id) && entries_[id].length != UINT32_MAX) {
            place_bucket(id);
        }
    }
}

}  // namespace dictenc
