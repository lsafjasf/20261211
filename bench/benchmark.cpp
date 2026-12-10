#include "blockcodec/decoder.hpp"
#include "blockcodec/raw_block.hpp"

#include <algorithm>
#include <chrono>
#include <cstdint>
#include <filesystem>
#include <fstream>
#include <iomanip>
#include <iostream>
#include <span>
#include <sstream>
#include <string>
#include <string_view>
#include <vector>

namespace {

using Bytes = std::vector<std::uint8_t>;
using Clock = std::chrono::steady_clock;
using blockcodec::DecodeError;
using blockcodec::Decoder;
using blockcodec::RawBlockBuilder;
using blockcodec::ValidationMode;

constexpr std::size_t kBlockBytes = 4U * 1024U * 1024U;
constexpr std::size_t kSeedBytes = 4096;
constexpr std::size_t kIterations = 192;
constexpr double kMinThroughputRatio = 0.65;
constexpr double kMaxPeakRssMiB = 256.0;

struct PseudoRandom {
    std::uint64_t state = 0x243f6a8885a308d3ULL;

    std::uint64_t next() {
        state ^= state >> 12U;
        state ^= state << 25U;
        state ^= state >> 27U;
        return state * 0x2545f4914f6cdd1dULL;
    }
};

std::uint64_t hash_bytes(std::span<const std::uint8_t> bytes) {
    std::uint64_t hash = 1469598103934665603ULL;
    for (const std::uint8_t value : bytes) {
        hash ^= value;
        hash *= 1099511628211ULL;
    }
    return hash;
}

void append_reference(Bytes& output, std::size_t distance,
                      std::size_t length) {
    output.reserve(output.size() + length);
    for (std::size_t index = 0; index < length; ++index) {
        output.push_back(output[output.size() - distance]);
    }
}

struct Workload {
    Bytes compressed;
    std::uint64_t output_hash = 0;
    std::size_t output_size = 0;
};

Workload make_workload() {
    PseudoRandom random;
    Bytes seed(kSeedBytes);
    for (std::uint8_t& value : seed) {
        value = static_cast<std::uint8_t>(random.next());
    }

    RawBlockBuilder builder;
    builder.literals(seed);
    Bytes reference = seed;
    const std::size_t first_match = 2U * 1024U * 1024U;
    builder.match(static_cast<std::uint16_t>(kSeedBytes), first_match);
    append_reference(reference, kSeedBytes, first_match);
    const std::size_t second_match = kBlockBytes - reference.size();
    builder.match(1, second_match);
    append_reference(reference, 1, second_match);

    Workload workload;
    workload.compressed = builder.finish();
    workload.output_hash = hash_bytes(reference);
    workload.output_size = reference.size();
    return workload;
}

struct Measurement {
    double seconds = 0.0;
    double mib_per_second = 0.0;
    std::uint64_t blocks = 0;
    std::uint64_t restored = 0;
};

Measurement measure(ValidationMode mode, const Workload& workload) {
    blockcodec::DecodeOptions options;
    options.mode = mode;
    Decoder decoder(options);

    for (std::size_t index = 0; index < 4; ++index) {
        const auto result = decoder.decode(workload.compressed);
        if (!result.ok() || decoder.output().size() != workload.output_size) {
            std::cerr << "warmup decode failed: "
                      << blockcodec::error_name(result.error) << "\n";
            return {};
        }
    }

    Measurement measurement;
    const auto started = Clock::now();
    for (std::size_t index = 0; index < kIterations; ++index) {
        const auto result = decoder.decode(workload.compressed);
        ++measurement.blocks;
        if (result.ok() && decoder.output().size() == workload.output_size &&
            hash_bytes(decoder.output()) == workload.output_hash) {
            ++measurement.restored;
        }
    }
    measurement.seconds = std::chrono::duration<double>(
                              Clock::now() - started)
                              .count();
    const double mib =
        static_cast<double>(measurement.blocks * workload.output_size) /
        (1024.0 * 1024.0);
    measurement.mib_per_second = mib / measurement.seconds;
    return measurement;
}

double peak_rss_mib() {
    std::ifstream status("/proc/self/status");
    std::string line;
    while (std::getline(status, line)) {
        if (line.starts_with("VmHWM:")) {
            std::istringstream values(line.substr(6));
            double kib = 0.0;
            values >> kib;
            return kib / 1024.0;
        }
    }
    return -1.0;
}

struct OutOfBoundsResult {
    std::uint64_t attempts = 0;
    std::uint64_t detected = 0;
    std::uint64_t correct_classification = 0;
    std::size_t history_before = 0;
    std::size_t history_after = 0;
};

OutOfBoundsResult run_out_of_bounds_corpus() {
    blockcodec::DecodeOptions options;
    options.window_size = 4096;
    Decoder decoder(options);

    Bytes prefix(64, 0x5a);
    RawBlockBuilder prefix_builder;
    prefix_builder.literals(prefix);
    const auto prefix_result = decoder.decode(prefix_builder.finish());
    if (!prefix_result.ok()) {
        return {};
    }

    OutOfBoundsResult result;
    result.history_before = decoder.history_size();
    for (std::size_t index = 0; index < 2000; ++index) {
        RawBlockBuilder builder;
        DecodeError expected = DecodeError::None;
        switch (index % 5) {
            case 0:
                builder.match(
                    static_cast<std::uint16_t>(65 + index % 4000), 4);
                expected = DecodeError::DistanceBeyondHistory;
                break;
            case 1:
                builder.match(
                    static_cast<std::uint16_t>(4097 + index % 1000), 4);
                expected = DecodeError::DistanceBeyondWindow;
                break;
            case 2:
                builder.match(0, 4);
                expected = DecodeError::ZeroOffset;
                break;
            case 3: {
                const auto block = builder.finish();
                Bytes truncated = block;
                truncated.push_back(0x10);
                truncated.push_back('x');
                truncated.push_back(0x00);
                const auto decode_result = decoder.decode(truncated);
                ++result.attempts;
                result.detected += !decode_result.ok();
                result.correct_classification +=
                    decode_result.error == DecodeError::TruncatedOffset;
                continue;
            }
            case 4: {
                Bytes truncated{0x0f, 0x01, 0x00};
                const auto decode_result = decoder.decode(truncated);
                ++result.attempts;
                result.detected += !decode_result.ok();
                result.correct_classification +=
                    decode_result.error == DecodeError::TruncatedMatchLength;
                continue;
            }
        }
        const auto decode_result = decoder.decode(builder.finish());
        ++result.attempts;
        result.detected += !decode_result.ok();
        result.correct_classification += decode_result.error == expected;
    }
    result.history_after = decoder.history_size();
    return result;
}

}  // namespace

int main(int argc, char** argv) {
    const std::string report_path =
        argc > 1 ? argv[1] : "artifacts/benchmark.json";
    const Workload workload = make_workload();

    const Measurement baseline_first = measure(ValidationMode::BlockLocal,
                                                workload);
    const Measurement strict_first = measure(ValidationMode::CrossBlock,
                                              workload);
    const Measurement baseline_second = measure(ValidationMode::BlockLocal,
                                                 workload);
    const Measurement strict_second = measure(ValidationMode::CrossBlock,
                                               workload);
    const Measurement& baseline =
        baseline_first.mib_per_second >= baseline_second.mib_per_second
            ? baseline_first
            : baseline_second;
    const Measurement& strict =
        strict_first.mib_per_second >= strict_second.mib_per_second
            ? strict_first
            : strict_second;
    const OutOfBoundsResult oob = run_out_of_bounds_corpus();
    const double peak_rss = peak_rss_mib();
    const double ratio =
        baseline.mib_per_second > 0.0
            ? strict.mib_per_second / baseline.mib_per_second
            : 0.0;

    const std::uint64_t legal_blocks = baseline.blocks + strict.blocks;
    const std::uint64_t restored_blocks =
        baseline.restored + strict.restored;
    const bool restoration_ok = legal_blocks != 0 &&
                                restored_blocks == legal_blocks;
    const bool oob_ok = oob.attempts != 0 &&
                        oob.detected == oob.attempts &&
                        oob.correct_classification == oob.attempts &&
                        oob.history_after == oob.history_before;
    const bool throughput_ok = ratio >= kMinThroughputRatio;
    const bool memory_ok = peak_rss >= 0.0 && peak_rss <= kMaxPeakRssMiB;
    const bool passed =
        restoration_ok && oob_ok && throughput_ok && memory_ok;

    std::ostringstream json;
    json << std::fixed << std::setprecision(3);
    json << "{\n"
         << "  \"legal_blocks\": " << legal_blocks << ",\n"
         << "  \"restored_blocks\": " << restored_blocks << ",\n"
         << "  \"restoration_rate\": "
         << (legal_blocks == 0 ? 0.0
                               : static_cast<double>(restored_blocks) /
                                     static_cast<double>(legal_blocks))
         << ",\n"
         << "  \"oob_attempts\": " << oob.attempts << ",\n"
         << "  \"oob_detected\": " << oob.detected << ",\n"
         << "  \"oob_detection_rate\": "
         << (oob.attempts == 0 ? 0.0
                               : static_cast<double>(oob.detected) /
                                     static_cast<double>(oob.attempts))
         << ",\n"
         << "  \"oob_correct_classification_rate\": "
         << (oob.attempts == 0
                 ? 0.0
                 : static_cast<double>(oob.correct_classification) /
                       static_cast<double>(oob.attempts))
         << ",\n"
         << "  \"bad_block_history_pollution\": "
         << (oob.history_after == oob.history_before ? 0 : 1) << ",\n"
         << "  \"baseline_mib_per_second\": " << baseline.mib_per_second
         << ",\n"
         << "  \"strict_mib_per_second\": " << strict.mib_per_second
         << ",\n"
         << "  \"throughput_ratio\": " << ratio << ",\n"
         << "  \"peak_rss_mib\": " << peak_rss << ",\n"
         << "  \"limits\": {\"min_throughput_ratio\": "
         << kMinThroughputRatio << ", \"max_peak_rss_mib\": "
         << kMaxPeakRssMiB << "},\n"
         << "  \"checks\": {\"restoration\": "
         << (restoration_ok ? "true" : "false")
         << ", \"oob_detection\": " << (oob_ok ? "true" : "false")
         << ", \"throughput\": " << (throughput_ok ? "true" : "false")
         << ", \"memory\": " << (memory_ok ? "true" : "false") << "},\n"
         << "  \"passed\": " << (passed ? "true" : "false") << "\n"
         << "}\n";

    std::error_code error;
    if (!report_path.empty()) {
        const std::filesystem::path path(report_path);
        if (path.has_parent_path()) {
            std::filesystem::create_directories(path.parent_path(), error);
        }
        std::ofstream report(path);
        if (!report) {
            std::cerr << "cannot write report: " << report_path << "\n";
            return 1;
        }
        report << json.str();
    }

    std::cout << "legal blocks: " << restored_blocks << '/' << legal_blocks
              << "\n"
              << "out-of-bounds: " << oob.detected << '/' << oob.attempts
              << "\n"
              << "throughput: strict " << strict.mib_per_second
              << " MiB/s, baseline " << baseline.mib_per_second
              << " MiB/s, ratio " << ratio << "\n"
              << "peak RSS: " << peak_rss << " MiB\n"
              << "result: " << (passed ? "PASS" : "FAIL") << "\n";
    return passed ? 0 : 1;
}
