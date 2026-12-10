#include "dictionary/dictionary.hpp"

#include <algorithm>
#include <chrono>
#include <cstdint>
#include <cstdio>
#include <filesystem>
#include <fstream>
#include <iostream>
#include <limits>
#include <string>
#include <string_view>

namespace {

using dictenc::ConsistencyMode;
using dictenc::Dictionary;
using dictenc::Id;
using dictenc::LoadOptions;

struct BenchmarkOptions {
    std::uint64_t count = 2000000;
    std::uint64_t delete_every = 10;
    double load_limit_seconds = 4.0;
    std::size_t memory_limit_bytes = dictenc::kDefaultMemoryLimit;
};

std::uint64_t parse_u64(std::string_view text) {
    std::size_t consumed = 0;
    const std::string copy(text);
    const unsigned long long value = std::stoull(copy, &consumed, 10);
    if (consumed != copy.size()) {
        throw std::runtime_error("invalid numeric option");
    }
    return static_cast<std::uint64_t>(value);
}

BenchmarkOptions parse_options(int argc, char** argv) {
    BenchmarkOptions options;
    for (int index = 1; index < argc; ++index) {
        const std::string_view flag = argv[index];
        if (flag == "--count" && index + 1 < argc) {
            options.count = parse_u64(argv[++index]);
        } else if (flag == "--delete-every" && index + 1 < argc) {
            options.delete_every = parse_u64(argv[++index]);
        } else if (flag == "--load-seconds" && index + 1 < argc) {
            options.load_limit_seconds = std::stod(argv[++index]);
        } else if (flag == "--max-memory-mb" && index + 1 < argc) {
            options.memory_limit_bytes = static_cast<std::size_t>(
                parse_u64(argv[++index]) * 1024ULL * 1024ULL);
        } else {
            throw std::runtime_error("unknown benchmark option");
        }
    }
    if (options.count == 0 || options.count >= UINT32_MAX - 1024ULL ||
        options.delete_every == 0) {
        throw std::runtime_error("benchmark count or delete interval is invalid");
    }
    return options;
}

std::string make_key(std::uint64_t index) {
    std::uint64_t mixed = index + 0x9e3779b97f4a7c15ULL;
    mixed = (mixed ^ (mixed >> 30)) * 0xbf58476d1ce4e5b9ULL;
    mixed = (mixed ^ (mixed >> 27)) * 0x94d049bb133111ebULL;
    mixed ^= mixed >> 31;
    char buffer[64];
    const int written =
        std::snprintf(buffer, sizeof(buffer), "key-%016llx-%016llx",
                      static_cast<unsigned long long>(index),
                      static_cast<unsigned long long>(mixed));
    return std::string(buffer, static_cast<std::size_t>(written));
}

std::uint64_t peak_rss_bytes() {
    std::ifstream status("/proc/self/status");
    std::string label;
    while (status >> label) {
        if (label == "VmHWM:") {
            std::uint64_t kib = 0;
            status >> kib;
            return kib * 1024ULL;
        }
        std::string rest;
        std::getline(status, rest);
    }
    return 0;
}

double elapsed_seconds(
    const std::chrono::steady_clock::time_point& start) {
    return std::chrono::duration<double>(std::chrono::steady_clock::now() -
                                         start)
        .count();
}

}  // namespace

int main(int argc, char** argv) {
    try {
        const BenchmarkOptions options = parse_options(argc, argv);
        const std::uint64_t capacity =
            options.count + std::max<std::uint64_t>(1024, options.count / 10);
        const std::string path =
            (std::filesystem::temp_directory_path() / "dictdb-benchmark.bin")
                .string();

        Dictionary dictionary(static_cast<Id>(capacity),
                              options.memory_limit_bytes);
        const auto insert_start = std::chrono::steady_clock::now();
        std::uint64_t postings = 0;
        for (std::uint64_t index = 0; index < options.count; ++index) {
            Id id = dictenc::kInvalidId;
            if (!dictionary.insert(make_key(index), &id) || id != index) {
                throw std::runtime_error("insertion failed");
            }
            ++postings;
        }
        const double insert_seconds = elapsed_seconds(insert_start);

        std::uint64_t deleted = 0;
        for (std::uint64_t index = 0; index < options.count;
             index += options.delete_every) {
            if (dictionary.erase(make_key(index))) {
                ++deleted;
            }
        }
        dictionary.save(path);
        const std::uint64_t file_bytes =
            std::filesystem::file_size(path);

        const auto load_start = std::chrono::steady_clock::now();
        LoadOptions load_options;
        load_options.mode = ConsistencyMode::Strict;
        load_options.max_memory_bytes = options.memory_limit_bytes;
        Dictionary loaded = Dictionary::load(path, load_options);
        const double load_seconds = elapsed_seconds(load_start);

        std::uint64_t recovered = 0;
        std::uint64_t deleted_resurrections = 0;
        for (std::uint64_t index = 0; index < options.count; ++index) {
            const std::string key = make_key(index);
            const bool expects_deleted = index % options.delete_every == 0;
            const auto found = loaded.find(key);
            const auto decoded = loaded.decode(static_cast<Id>(index));
            if (expects_deleted) {
                if (found.has_value() || decoded.has_value()) {
                    ++deleted_resurrections;
                }
            } else if (found.has_value() && *found == key &&
                       decoded.has_value() && *decoded == key) {
                ++recovered;
            }
        }

        std::uint64_t out_of_bounds_hits = 0;
        const std::uint64_t probe_count =
            std::min<std::uint64_t>(100000, UINT32_MAX - capacity);
        for (std::uint64_t offset = 0; offset < probe_count; ++offset) {
            if (loaded.decode(static_cast<Id>(capacity + offset)).has_value()) {
                ++out_of_bounds_hits;
            }
        }
        if (loaded.decode(UINT32_MAX).has_value()) {
            ++out_of_bounds_hits;
        }

        const std::uint64_t expected_active = postings - deleted;
        const dictenc::ValidationReport consistency =
            loaded.validate_consistency();
        const dictenc::MemoryUsage memory = loaded.memory_usage();
        const std::uint64_t index_bytes =
            memory.bitmap_bytes + memory.entry_bytes + memory.hash_bytes;
        const double recovery_rate =
            expected_active == 0
                ? 100.0
                : 100.0 * static_cast<double>(recovered) /
                      static_cast<double>(expected_active);
        const double index_key_ratio =
            memory.key_bytes == 0
                ? 0.0
                : static_cast<double>(index_bytes) /
                      static_cast<double>(memory.key_bytes);
        const std::uint64_t rss_bytes = peak_rss_bytes();

        const bool passed =
            load_seconds <= options.load_limit_seconds &&
            recovered == expected_active &&
            deleted_resurrections == 0 && out_of_bounds_hits == 0 &&
            consistency.consistent && memory.total() <= options.memory_limit_bytes &&
            rss_bytes <= options.memory_limit_bytes &&
            index_key_ratio <= 1.20;

        std::cout << "{\"keys\":" << options.count
                  << ",\"deleted\":" << deleted
                  << ",\"active\":" << loaded.size()
                  << ",\"file_bytes\":" << file_bytes
                  << ",\"insert_seconds\":" << insert_seconds
                  << ",\"load_seconds\":" << load_seconds
                  << ",\"load_limit_seconds\":" << options.load_limit_seconds
                  << ",\"recovered\":" << recovered
                  << ",\"recovery_rate\":" << recovery_rate
                  << ",\"deleted_resurrections\":" << deleted_resurrections
                  << ",\"out_of_bounds_hits\":" << out_of_bounds_hits
                  << ",\"consistent\":" << (consistency.consistent ? "true" : "false")
                  << ",\"memory_bytes\":" << memory.total()
                  << ",\"index_bytes\":" << index_bytes
                  << ",\"key_bytes\":" << memory.key_bytes
                  << ",\"index_key_ratio\":" << index_key_ratio
                  << ",\"peak_rss_bytes\":" << rss_bytes
                  << ",\"memory_limit_bytes\":" << options.memory_limit_bytes
                  << ",\"passed\":" << (passed ? "true" : "false") << "}\n";

        std::filesystem::remove(path);
        return passed ? 0 : 1;
    } catch (const std::exception& error) {
        std::cerr << "benchmark error: " << error.what() << '\n';
        return 2;
    }
}
