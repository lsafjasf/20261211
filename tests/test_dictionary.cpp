#include "dictionary/dictionary.hpp"

#include <algorithm>
#include <chrono>
#include <cstdio>
#include <cstdint>
#include <cstring>
#include <filesystem>
#include <fstream>
#include <iostream>
#include <stdexcept>
#include <string>
#include <string_view>
#include <unordered_map>
#include <vector>

namespace {

using dictenc::ConsistencyMode;
using dictenc::Dictionary;
using dictenc::DictionaryError;
using dictenc::Id;

int g_checks = 0;
int g_failures = 0;

#define CHECK(condition)                                                        \
    do {                                                                        \
        ++g_checks;                                                             \
        if (!(condition)) {                                                     \
            ++g_failures;                                                       \
            std::cerr << __FILE__ << ':' << __LINE__                            \
                      << ": CHECK failed: " #condition << '\n';                 \
        }                                                                       \
    } while (false)

template <typename Exception, typename Fn>
bool throws(Fn&& function) {
    try {
        function();
    } catch (const Exception&) {
        return true;
    } catch (...) {
        return false;
    }
    return false;
}

std::string unique_path(std::string_view stem) {
    const auto stamp = std::chrono::steady_clock::now()
                           .time_since_epoch()
                           .count();
    return (std::filesystem::temp_directory_path() /
            ("dictdb-" + std::string(stem) + "-" + std::to_string(stamp) +
             ".bin"))
        .string();
}

std::string make_key(std::uint64_t index) {
    char buffer[64];
    const int written =
        std::snprintf(buffer, sizeof(buffer), "key-%016llu",
                      static_cast<unsigned long long>(index));
    return std::string(buffer, static_cast<std::size_t>(written));
}

std::vector<unsigned char> read_file(const std::string& path) {
    std::ifstream input(path, std::ios::binary);
    if (!input) {
        throw std::runtime_error("cannot read test file");
    }
    return std::vector<unsigned char>(
        std::istreambuf_iterator<char>(input),
        std::istreambuf_iterator<char>());
}

void write_file(const std::string& path,
                const std::vector<unsigned char>& bytes) {
    std::ofstream output(path, std::ios::binary | std::ios::trunc);
    output.write(reinterpret_cast<const char*>(bytes.data()),
                 static_cast<std::streamsize>(bytes.size()));
    if (!output) {
        throw std::runtime_error("cannot write test file");
    }
}

void put_u64(unsigned char* out, std::uint64_t value) {
    for (int index = 0; index < 8; ++index) {
        out[index] = static_cast<unsigned char>(value >> (8 * index));
    }
}

std::uint64_t get_u64(const unsigned char* in) {
    std::uint64_t value = 0;
    for (int index = 0; index < 8; ++index) {
        value |= static_cast<std::uint64_t>(in[index]) << (8 * index);
    }
    return value;
}

void repair_checksum(std::vector<unsigned char>& bytes) {
    constexpr std::uint64_t fnv_offset = 1469598103934665603ULL;
    constexpr std::uint64_t fnv_prime = 1099511628211ULL;
    std::fill(bytes.begin() + 48, bytes.begin() + 56, 0);
    std::uint64_t hash = fnv_offset;
    for (unsigned char byte : bytes) {
        hash ^= byte;
        hash *= fnv_prime;
    }
    put_u64(bytes.data() + 48, hash);
}

void set_bitmap_bit(std::vector<unsigned char>& bytes, bool deletion,
                    Id id) {
    const std::uint64_t words = get_u64(bytes.data() + 32);
    const std::uint64_t bitmaps = 64ULL + (deletion ? words * 8ULL : 0ULL);
    const std::uint64_t byte = bitmaps + id / 8ULL;
    bytes[static_cast<std::size_t>(byte)] |=
        static_cast<unsigned char>(1U << (id % 8U));
    repair_checksum(bytes);
}

void test_basic_roundtrip() {
    const std::string path = unique_path("basic");
    Dictionary dictionary(32);
    Id empty_id = dictenc::kInvalidId;
    Id alpha_id = dictenc::kInvalidId;
    Id beta_id = dictenc::kInvalidId;
    CHECK(dictionary.insert("", &empty_id));
    CHECK(dictionary.insert("alpha", &alpha_id));
    CHECK(dictionary.insert("beta", &beta_id));
    CHECK(empty_id == 0);
    CHECK(alpha_id == 1);
    CHECK(beta_id == 2);
    CHECK(dictionary.find("alpha") == std::optional<std::string_view>("alpha"));
    CHECK(dictionary.erase("alpha"));
    CHECK(dictionary.decode(alpha_id) == std::nullopt);
    CHECK(dictionary.find("alpha") == std::nullopt);
    CHECK(dictionary.is_deleted(alpha_id));
    CHECK(!dictionary.is_inserted(alpha_id));

    Id replacement = dictenc::kInvalidId;
    CHECK(dictionary.insert("alpha", &replacement));
    CHECK(replacement == 3);
    CHECK(dictionary.find("alpha") == std::optional<std::string_view>("alpha"));
    CHECK(dictionary.decode(alpha_id) == std::nullopt);
    CHECK(dictionary.validate_consistency().consistent);
    dictionary.save(path);

    Dictionary loaded = Dictionary::load(path);
    CHECK(loaded.size() == 3);
    CHECK(loaded.find("") == std::optional<std::string_view>(""));
    CHECK(loaded.find("beta") == std::optional<std::string_view>("beta"));
    CHECK(loaded.find("alpha") == std::optional<std::string_view>("alpha"));
    CHECK(loaded.decode(alpha_id) == std::nullopt);
    CHECK(loaded.validate_consistency().consistent);
    CHECK(loaded.memory_usage().total() <= dictenc::kDefaultMemoryLimit);
    std::filesystem::remove(path);
}

void test_bulk_recovery_and_bounds() {
    constexpr std::uint64_t count = 50000;
    constexpr std::uint64_t capacity = count + 2048;
    const std::string path = unique_path("bulk");

    Dictionary dictionary(static_cast<Id>(capacity));
    for (std::uint64_t index = 0; index < count; ++index) {
        Id id = dictenc::kInvalidId;
        CHECK(dictionary.insert(make_key(index), &id));
        CHECK(id == index);
    }
    std::uint64_t deleted = 0;
    for (std::uint64_t index = 0; index < count; index += 7) {
        CHECK(dictionary.erase(make_key(index)));
        ++deleted;
    }
    const std::uint64_t expected_active = count - deleted;
    CHECK(dictionary.size() == expected_active);
    CHECK(dictionary.validate_consistency().consistent);
    dictionary.save(path);

    Dictionary loaded = Dictionary::load(path);
    CHECK(loaded.size() == expected_active);
    std::uint64_t recovered = 0;
    std::uint64_t deleted_resurrections = 0;
    for (std::uint64_t index = 0; index < count; ++index) {
        const std::string key = make_key(index);
        const auto value = loaded.find(key);
        const auto decoded = loaded.decode(static_cast<Id>(index));
        const bool is_deleted = index % 7 == 0;
        if (is_deleted) {
            if (value.has_value() || decoded.has_value()) {
                ++deleted_resurrections;
            }
        } else if (value.has_value() && *value == key && decoded.has_value() &&
                   *decoded == key) {
            ++recovered;
        }
    }
    CHECK(deleted_resurrections == 0);
    CHECK(recovered == expected_active);
    CHECK(recovered * 100U / expected_active == 100U);

    std::uint64_t out_of_bounds_hits = 0;
    for (std::uint64_t index = capacity; index < capacity + 20000; ++index) {
        if (loaded.decode(static_cast<Id>(index)).has_value()) {
            ++out_of_bounds_hits;
        }
    }
    if (loaded.decode(UINT32_MAX).has_value()) {
        ++out_of_bounds_hits;
    }
    CHECK(out_of_bounds_hits == 0);
    CHECK(loaded.validate_consistency().consistent);
    CHECK(loaded.memory_usage().total() <= dictenc::kDefaultMemoryLimit);
    std::filesystem::remove(path);
}

void test_bitmap_consistency_modes() {
    const std::string path = unique_path("bitmap");
    Dictionary dictionary(64);
    Id a = dictenc::kInvalidId;
    Id b = dictenc::kInvalidId;
    Id c = dictenc::kInvalidId;
    CHECK(dictionary.insert("a", &a));
    CHECK(dictionary.insert("b", &b));
    CHECK(dictionary.insert("c", &c));
    dictionary.save(path);

    std::vector<unsigned char> bytes = read_file(path);
    set_bitmap_bit(bytes, true, b);
    write_file(path, bytes);

    dictenc::LoadOptions strict;
    strict.mode = ConsistencyMode::Strict;
    CHECK((throws<DictionaryError>(
        [&] { (void)Dictionary::load(path, strict); })));

    dictenc::LoadOptions repair;
    repair.mode = ConsistencyMode::Repair;
    Dictionary repaired = Dictionary::load(path, repair);
    CHECK(repaired.size() == 2);
    CHECK(repaired.decode(b) == std::nullopt);
    CHECK(repaired.find("b") == std::nullopt);
    CHECK(repaired.find("a") == std::optional<std::string_view>("a"));
    CHECK(repaired.find("c") == std::optional<std::string_view>("c"));
    CHECK(repaired.last_load_repair().overlap == 1);
    CHECK(repaired.validate_consistency().consistent);
    std::filesystem::remove(path);
}

void test_checksum_and_memory_guards() {
    const std::string path = unique_path("guard");
    Dictionary dictionary(128);
    for (int index = 0; index < 20; ++index) {
        CHECK(dictionary.insert("guard-" + std::to_string(index)));
    }
    dictionary.save(path);
    std::vector<unsigned char> bytes = read_file(path);
    bytes.back() ^= 0x5AU;
    write_file(path, bytes);

    const std::string captured_path = path;
    CHECK(throws<DictionaryError>(
        [captured_path] { (void)Dictionary::load(captured_path); }));

    CHECK(throws<DictionaryError>(
        [] { Dictionary too_large(33U * 1024U * 1024U); }));

    dictenc::LoadOptions tiny;
    tiny.max_memory_bytes = 1024U * 1024U;
    CHECK(throws<DictionaryError>(
        [captured_path, tiny] { (void)Dictionary::load(captured_path, tiny); }));
    std::filesystem::remove(path);
}

void test_randomized_operations() {
    const std::string path = unique_path("random");
    Dictionary dictionary(100000);
    std::unordered_map<std::string, Id> reference;
    std::uint64_t state = 0x9e3779b97f4a7c15ULL;
    const auto next_random = [&state]() {
        state ^= state << 13;
        state ^= state >> 7;
        state ^= state << 17;
        return state;
    };

    for (int operation = 0; operation < 20000; ++operation) {
        const std::string key = make_key(next_random() % 5000);
        if (next_random() % 10 < 6) {
            Id expected = dictenc::kInvalidId;
            const auto found = reference.find(key);
            if (found != reference.end()) {
                expected = found->second;
            }
            Id actual = dictenc::kInvalidId;
            CHECK(dictionary.insert(key, &actual));
            if (found == reference.end()) {
                reference.emplace(key, actual);
            } else {
                CHECK(actual == expected);
            }
        } else {
            const auto found = reference.find(key);
            const bool expected = found != reference.end();
            CHECK(dictionary.erase(key) == expected);
            if (found != reference.end()) {
                reference.erase(found);
            }
        }
    }
    CHECK(dictionary.size() == reference.size());
    CHECK(dictionary.validate_consistency().consistent);
    for (const auto& [key, id] : reference) {
        CHECK(dictionary.decode(id) == std::optional<std::string_view>(key));
        CHECK(dictionary.find_id(key) == std::optional<Id>(id));
    }
    dictionary.save(path);
    Dictionary loaded = Dictionary::load(path);
    for (const auto& [key, id] : reference) {
        CHECK(loaded.decode(id) == std::optional<std::string_view>(key));
        CHECK(loaded.find_id(key) == std::optional<Id>(id));
    }
    CHECK(loaded.size() == reference.size());
    CHECK(loaded.validate_consistency().consistent);
    std::filesystem::remove(path);
}

void test_all_deleted_snapshot() {
    const std::string path = unique_path("all-deleted");
    Dictionary dictionary(100);
    for (int index = 0; index < 10; ++index) {
        CHECK(dictionary.insert("gone-" + std::to_string(index)));
    }
    for (int index = 0; index < 10; ++index) {
        CHECK(dictionary.erase("gone-" + std::to_string(index)));
    }
    CHECK(dictionary.size() == 0);
    dictionary.save(path);

    Dictionary loaded = Dictionary::load(path);
    CHECK(loaded.size() == 0);
    for (Id id = 0; id < 10; ++id) {
        CHECK(loaded.decode(id) == std::nullopt);
        CHECK(!loaded.find("gone-" + std::to_string(id)).has_value());
    }
    Id replacement = dictenc::kInvalidId;
    CHECK(loaded.insert("new-key", &replacement));
    CHECK(replacement == 10);
    CHECK(loaded.find("new-key") == std::optional<std::string_view>("new-key"));
    CHECK(loaded.decode(0) == std::nullopt);
    CHECK(loaded.validate_consistency().consistent);
    std::filesystem::remove(path);
}

}  // namespace

int main() {
    try {
        test_basic_roundtrip();
        test_bulk_recovery_and_bounds();
        test_bitmap_consistency_modes();
        test_checksum_and_memory_guards();
        test_randomized_operations();
        test_all_deleted_snapshot();
    } catch (const std::exception& error) {
        std::cerr << "uncaught test error: " << error.what() << '\n';
        ++g_failures;
    }
    std::cout << g_checks << " checks, " << g_failures << " failure(s)\n";
    return g_failures == 0 ? 0 : 1;
}
