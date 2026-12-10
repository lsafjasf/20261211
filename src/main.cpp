#include "dictionary/dictionary.hpp"

#include <algorithm>
#include <chrono>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <filesystem>
#include <iostream>
#include <limits>
#include <string>
#include <string_view>
#include <vector>

namespace {

using dictenc::ConsistencyMode;
using dictenc::Dictionary;
using dictenc::DictionaryError;
using dictenc::Id;
using dictenc::LoadOptions;

std::string option_value(const std::vector<std::string>& args,
                         const std::string& name,
                         const std::string& fallback) {
    for (std::size_t index = 0; index + 1 < args.size(); ++index) {
        if (args[index] == name) {
            return args[index + 1];
        }
    }
    return fallback;
}

bool has_flag(const std::vector<std::string>& args, const std::string& name) {
    return std::find(args.begin(), args.end(), name) != args.end();
}

std::uint64_t parse_u64(std::string_view text, std::string_view label) {
    std::size_t consumed = 0;
    const std::string copy(text);
    unsigned long long value = 0;
    try {
        value = std::stoull(copy, &consumed, 10);
    } catch (const std::exception&) {
        throw DictionaryError("invalid " + std::string(label) + ": " +
                              std::string(text));
    }
    if (consumed != copy.size()) {
        throw DictionaryError("invalid " + std::string(label) + ": " +
                              std::string(text));
    }
    return static_cast<std::uint64_t>(value);
}

LoadOptions parse_load_options(const std::vector<std::string>& args) {
    LoadOptions options;
    options.mode = dictenc::parse_consistency_mode(
        option_value(args, "--mode", "strict"));
    const std::uint64_t memory_mb =
        parse_u64(option_value(args, "--max-memory-mb", "512"),
                  "memory limit");
    if (memory_mb == 0 ||
        memory_mb > std::numeric_limits<std::size_t>::max() / (1024ULL * 1024ULL)) {
        throw DictionaryError("memory limit is out of range");
    }
    options.max_memory_bytes =
        static_cast<std::size_t>(memory_mb * 1024ULL * 1024ULL);
    options.verify_checksum = !has_flag(args, "--no-checksum");
    return options;
}

std::string make_key(std::uint64_t index) {
    char buffer[64];
    const int written =
        std::snprintf(buffer, sizeof(buffer), "key-%016llu",
                      static_cast<unsigned long long>(index));
    if (written <= 0) {
        throw DictionaryError("failed to format key");
    }
    return std::string(buffer, static_cast<std::size_t>(written));
}

void print_usage() {
    std::cout
        << "Usage:\n"
        << "  dictdb build <snapshot> [--count N] [--capacity N]\n"
        << "               [--delete-every N] [--mode strict|repair]\n"
        << "               [--max-memory-mb N]\n"
        << "  dictdb inspect <snapshot> [--mode strict|repair] [--no-checksum]\n"
        << "  dictdb verify <snapshot> [--mode strict|repair] [--no-checksum]\n"
        << "  dictdb get <snapshot> <key> [--mode strict|repair]\n"
        << "  dictdb decode <snapshot> <id> [--mode strict|repair]\n";
}

int command_build(const std::vector<std::string>& args) {
    if (args.empty()) {
        throw DictionaryError("build requires a snapshot path");
    }
    const std::string& path = args.front();
    const std::uint64_t count = parse_u64(option_value(args, "--count", "100000"),
                                          "count");
    const std::uint64_t delete_every =
        parse_u64(option_value(args, "--delete-every", "0"), "delete interval");
    const std::uint64_t default_capacity =
        count + std::max<std::uint64_t>(1024, count / 10);
    const std::uint64_t capacity =
        parse_u64(option_value(args, "--capacity",
                               std::to_string(default_capacity)),
                  "capacity");
    if (count > std::numeric_limits<Id>::max() - 1ULL ||
        capacity > std::numeric_limits<Id>::max() - 1ULL ||
        capacity < count) {
        throw DictionaryError("count or capacity is out of range");
    }

    const LoadOptions options = parse_load_options(args);
    Dictionary dictionary(static_cast<Id>(capacity), options.max_memory_bytes);
    dictionary.set_consistency_mode(options.mode);
    const auto start = std::chrono::steady_clock::now();
    for (std::uint64_t index = 0; index < count; ++index) {
        Id id = dictenc::kInvalidId;
        if (!dictionary.insert(make_key(index), &id) || id != index) {
            throw DictionaryError("insert failed at key " + std::to_string(index));
        }
    }
    std::uint64_t deleted = 0;
    if (delete_every != 0) {
        for (std::uint64_t index = 0; index < count; index += delete_every) {
            if (dictionary.erase(make_key(index))) {
                ++deleted;
            }
        }
    }
    dictionary.save(path);
    const auto elapsed = std::chrono::duration_cast<std::chrono::milliseconds>(
                             std::chrono::steady_clock::now() - start)
                             .count();
    const dictenc::MemoryUsage memory = dictionary.memory_usage();
    std::cout << "{\"snapshot\":\"" << path << "\",\"inserted\":" << count
              << ",\"deleted\":" << deleted
              << ",\"active\":" << dictionary.size()
              << ",\"capacity\":" << dictionary.capacity()
              << ",\"mode\":\"" << dictenc::to_string(options.mode) << "\""
              << ",\"memory_bytes\":" << memory.total()
              << ",\"elapsed_ms\":" << elapsed << "}\n";
    return 0;
}

}  // namespace

namespace {

void print_report(const std::string& path, const Dictionary& dictionary,
                  const dictenc::ValidationReport& report,
                  const dictenc::MemoryUsage& memory) {
    const std::uint64_t index_bytes =
        memory.bitmap_bytes + memory.entry_bytes + memory.hash_bytes;
    std::cout << "{\"snapshot\":\"" << path << "\""
              << ",\"consistency_mode\":\""
              << dictenc::to_string(dictionary.consistency_mode()) << "\""
              << ",\"capacity\":" << dictionary.capacity()
              << ",\"active\":" << dictionary.size()
              << ",\"consistent\":" << (report.consistent ? "true" : "false")
              << ",\"bitmaps\":{\"insertion_only\":" << report.insertion_only
              << ",\"deletion_only\":" << report.deletion_only
              << ",\"overlap\":" << report.overlap
              << ",\"missing_records\":" << report.missing_records
              << ",\"dangling_records\":" << report.dangling_records
              << ",\"index_mismatches\":" << report.index_mismatches << "}"
              << ",\"last_load_repair\":{\"overlap\":"
              << dictionary.last_load_repair().overlap
              << ",\"missing_records\":"
              << dictionary.last_load_repair().missing_records
              << ",\"dangling_records\":"
              << dictionary.last_load_repair().dangling_records << "}"
              << ",\"memory\":{\"bitmap_bytes\":" << memory.bitmap_bytes
              << ",\"entry_bytes\":" << memory.entry_bytes
              << ",\"hash_bytes\":" << memory.hash_bytes
              << ",\"key_bytes\":" << memory.key_bytes
              << ",\"index_bytes\":" << index_bytes
              << ",\"total_bytes\":" << memory.total() << "}}\n";
}

int command_inspect(const std::vector<std::string>& args, bool require_consistent) {
    if (args.empty()) {
        throw DictionaryError("inspect requires a snapshot path");
    }
    const std::string& path = args.front();
    const LoadOptions options = parse_load_options(args);
    Dictionary dictionary = Dictionary::load(path, options);
    const dictenc::ValidationReport report = dictionary.validate_consistency();
    print_report(path, dictionary, report, dictionary.memory_usage());
    return require_consistent && !report.consistent ? 1 : 0;
}

int command_get(const std::vector<std::string>& args) {
    if (args.size() < 2) {
        throw DictionaryError("get requires a snapshot path and key");
    }
    const LoadOptions options = parse_load_options(args);
    Dictionary dictionary = Dictionary::load(args[0], options);
    const auto value = dictionary.find(args[1]);
    if (!value.has_value()) {
        std::cout << "null\n";
        return 1;
    }
    std::cout << *value << '\n';
    return 0;
}

int command_decode(const std::vector<std::string>& args) {
    if (args.size() < 2) {
        throw DictionaryError("decode requires a snapshot path and id");
    }
    const std::uint64_t raw_id = parse_u64(args[1], "id");
    const LoadOptions options = parse_load_options(args);
    Dictionary dictionary = Dictionary::load(args[0], options);
    if (raw_id > std::numeric_limits<Id>::max()) {
        std::cout << "null\n";
        return 1;
    }
    const auto value = dictionary.decode(static_cast<Id>(raw_id));
    if (!value.has_value()) {
        std::cout << "null\n";
        return 1;
    }
    std::cout << *value << '\n';
    return 0;
}

}  // namespace

int main(int argc, char** argv) {
    try {
        if (argc < 2) {
            print_usage();
            return 2;
        }
        const std::string command = argv[1];
        const std::vector<std::string> args(argv + 2, argv + argc);
        if (command == "build") {
            return command_build(args);
        }
        if (command == "inspect") {
            return command_inspect(args, false);
        }
        if (command == "verify") {
            return command_inspect(args, true);
        }
        if (command == "get") {
            return command_get(args);
        }
        if (command == "decode") {
            return command_decode(args);
        }
        if (command == "--help" || command == "-h" || command == "help") {
            print_usage();
            return 0;
        }
        throw DictionaryError("unknown command: " + command);
    } catch (const std::exception& error) {
        std::cerr << "error: " << error.what() << '\n';
        return 2;
    }
}
