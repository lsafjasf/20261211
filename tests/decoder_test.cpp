#include "blockcodec/container.hpp"
#include "blockcodec/decoder.hpp"
#include "blockcodec/raw_block.hpp"

#include <algorithm>
#include <array>
#include <cstdint>
#include <cstring>
#include <iostream>
#include <sstream>
#include <string>
#include <string_view>
#include <vector>

namespace {

int failures = 0;

#define CHECK(condition)                                                     \
    do {                                                                     \
        if (!(condition)) {                                                  \
            std::cerr << __FILE__ << ':' << __LINE__                         \
                      << ": CHECK failed: " #condition "\n";                 \
            ++failures;                                                      \
        }                                                                    \
    } while (false)

#define CHECK_EQ(actual, expected)                                           \
    do {                                                                     \
        const auto actual_value = (actual);                                  \
        const auto expected_value = (expected);                              \
        if (!(actual_value == expected_value)) {                             \
            std::cerr << __FILE__ << ':' << __LINE__                         \
                      << ": CHECK_EQ failed: " #actual " == " #expected      \
                      << " (" << actual_value << " vs " << expected_value    \
                      << ")\n";                                              \
            ++failures;                                                      \
        }                                                                    \
    } while (false)

using Bytes = std::vector<std::uint8_t>;
using blockcodec::DecodeError;
using blockcodec::Decoder;
using blockcodec::RawBlockBuilder;
using blockcodec::ValidationMode;

Bytes bytes(std::string_view text) {
    return Bytes(text.begin(), text.end());
}

std::string text(std::span<const std::uint8_t> value) {
    return std::string(reinterpret_cast<const char*>(value.data()),
                       value.size());
}

Bytes block_with_literals(std::string_view value) {
    RawBlockBuilder builder;
    builder.literals(bytes(value));
    return builder.finish();
}

void check_decoded(Decoder& decoder, const Bytes& block,
                   std::string_view expected) {
    const auto result = decoder.decode(block);
    CHECK(result.ok());
    if (!result.ok()) {
        std::cerr << "  decode error: "
                  << blockcodec::error_name(result.error) << "\n";
        return;
    }
    CHECK_EQ(text(decoder.output()), std::string(expected));
    CHECK_EQ(result.output_bytes, expected.size());
}

void test_literals_and_empty_block() {
    Decoder decoder;
    check_decoded(decoder, block_with_literals("hello block codec"),
                  "hello block codec");
    check_decoded(decoder, Bytes{}, "");
    CHECK_EQ(decoder.stats().blocks_ok, 2U);
}

void test_overlapping_copy_within_block() {
    Decoder decoder;
    RawBlockBuilder builder;
    builder.literals(bytes("ab")).match(2, 8);
    check_decoded(decoder, builder.finish(), "ababababab");

    RawBlockBuilder single_byte;
    single_byte.literals(bytes("z")).match(1, 4096);
    check_decoded(decoder, single_byte.finish(),
                  std::string(4097, 'z'));
}

void test_cross_block_reference() {
    Decoder decoder;
    check_decoded(decoder, block_with_literals("abcdefghijklmnop"),
                  "abcdefghijklmnop");

    RawBlockBuilder builder;
    builder.literals(bytes("XY")).match(10, 6);
    check_decoded(decoder, builder.finish(), "XYijklmn");
    CHECK_EQ(decoder.stats().cross_block_matches, 1U);
}

void test_cross_boundary_overlap() {
    Decoder decoder;
    check_decoded(decoder, block_with_literals("abcde"), "abcde");

    RawBlockBuilder builder;
    builder.literals(bytes("X")).match(4, 8);
    check_decoded(decoder, builder.finish(), "XcdeXcdeX");
}

void test_truncated_window_is_rejected() {
    Decoder decoder;
    RawBlockBuilder builder;
    builder.literals(bytes("x")).match(4, 4);
    const auto result = decoder.decode(builder.finish());
    CHECK(!result.ok());
    CHECK(result.error == DecodeError::DistanceBeyondHistory);
    CHECK(decoder.output().empty());
    CHECK_EQ(decoder.history_size(), 0U);
}

void test_overlong_distance_is_rejected() {
    blockcodec::DecodeOptions options;
    options.window_size = 8;
    Decoder decoder(options);
    check_decoded(decoder, block_with_literals("0123456789abcdef"),
                  "0123456789abcdef");

    RawBlockBuilder builder;
    builder.literals(bytes("Q")).match(12, 4);
    const auto result = decoder.decode(builder.finish());
    CHECK(!result.ok());
    CHECK(result.error == DecodeError::DistanceBeyondWindow);
    CHECK_EQ(decoder.history_size(), 8U);
}

void test_block_local_mode_has_no_cross_block_history() {
    blockcodec::DecodeOptions options;
    options.mode = ValidationMode::BlockLocal;
    Decoder decoder(options);
    check_decoded(decoder, block_with_literals("abcdefgh"), "abcdefgh");

    RawBlockBuilder builder;
    builder.match(4, 4);
    const auto result = decoder.decode(builder.finish());
    CHECK(!result.ok());
    CHECK(result.error == DecodeError::DistanceBeyondHistory);
    CHECK_EQ(decoder.history_size(), 0U);
}

void test_bad_block_does_not_pollute_history() {
    Decoder decoder;
    check_decoded(decoder, block_with_literals("abcd"), "abcd");

    RawBlockBuilder bad;
    bad.literals(bytes("BAD")).match(100, 4);
    const auto rejected = decoder.decode(bad.finish());
    CHECK(!rejected.ok());
    CHECK(rejected.error == DecodeError::DistanceBeyondHistory);
    CHECK(decoder.output().empty());
    CHECK_EQ(decoder.history_size(), 4U);

    RawBlockBuilder next;
    next.match(4, 4);
    check_decoded(decoder, next.finish(), "abcd");
    CHECK_EQ(decoder.stats().blocks_rejected, 1U);
}

void test_declared_size_is_checked_before_commit() {
    Decoder decoder;
    check_decoded(decoder, block_with_literals("wxyz"), "wxyz");
    const auto rejected = decoder.decode(block_with_literals("bad"), 99);
    CHECK(!rejected.ok());
    CHECK(rejected.error == DecodeError::DeclaredSizeMismatch);
    CHECK_EQ(decoder.history_size(), 4U);

    RawBlockBuilder next;
    next.match(4, 4);
    check_decoded(decoder, next.finish(), "wxyz");
}

void test_validate_does_not_commit() {
    Decoder decoder;
    const auto valid = decoder.validate(block_with_literals("abcdefgh"));
    CHECK(valid.ok());
    CHECK(!valid.committed);
    CHECK(decoder.output().empty());
    CHECK_EQ(decoder.history_size(), 0U);

    RawBlockBuilder builder;
    builder.match(4, 4);
    const auto result = decoder.decode(builder.finish());
    CHECK(!result.ok());
    CHECK(result.error == DecodeError::DistanceBeyondHistory);
}

void test_malformed_sequences() {
    Decoder decoder;
    CHECK(decoder.decode(Bytes{0xf0}).error ==
          DecodeError::TruncatedLiterals);
    CHECK(decoder.decode(Bytes{0x10, 'a', 0x01}).error ==
          DecodeError::TruncatedOffset);
    CHECK(decoder.decode(Bytes{0x0f, 0x01, 0x00}).error ==
          DecodeError::TruncatedMatchLength);
    CHECK(decoder.decode(Bytes{0x00, 0x00, 0x00}).error ==
          DecodeError::ZeroOffset);
    CHECK_EQ(decoder.history_size(), 0U);
}

void test_limits() {
    blockcodec::DecodeOptions output_options;
    output_options.max_block_output = 8;
    Decoder output_decoder(output_options);
    const auto output_result =
        output_decoder.decode(block_with_literals("0123456789"));
    CHECK(output_result.error == DecodeError::OutputLimitExceeded);
    CHECK(output_decoder.output().empty());

    blockcodec::DecodeOptions input_options;
    input_options.max_block_input = 2;
    Decoder input_decoder(input_options);
    const auto input_result =
        input_decoder.decode(block_with_literals("0123456789"));
    CHECK(input_result.error == DecodeError::InputLimitExceeded);
}

struct PseudoRandom {
    std::uint64_t state = 0x9e3779b97f4a7c15ULL;

    std::uint64_t next() {
        state ^= state >> 12U;
        state ^= state << 25U;
        state ^= state >> 27U;
        return state * 0x2545f4914f6cdd1dULL;
    }

    std::size_t below(std::size_t limit) {
        return limit == 0 ? 0
                          : static_cast<std::size_t>(next() % limit);
    }
};

void append_reference(Bytes& output, std::size_t distance,
                      std::size_t length) {
    CHECK(distance <= output.size());
    for (std::size_t index = 0; index < length; ++index) {
        output.push_back(output[output.size() - distance]);
    }
}

void test_generated_legal_corpus() {
    PseudoRandom random;
    Decoder decoder;
    Bytes reference;
    std::size_t expected_cross_block = 0;
    std::size_t expected_overlap = 0;
    std::size_t expected_matches = 0;

    for (std::size_t block_index = 0; block_index < 320; ++block_index) {
        RawBlockBuilder builder;
        Bytes literals;
        const std::size_t literal_count = 1 + random.below(48);
        literals.reserve(literal_count);
        for (std::size_t index = 0; index < literal_count; ++index) {
            literals.push_back(
                static_cast<std::uint8_t>(random.next() & 0xffU));
        }
        builder.literals(literals);
        reference.insert(reference.end(), literals.begin(), literals.end());
        const std::size_t start = reference.size() - literals.size();

        const std::size_t match_count =
            block_index == 0 ? 0 : 1 + random.below(4);
        for (std::size_t match_index = 0; match_index < match_count;
             ++match_index) {
            const std::size_t local = reference.size() - start;
            const std::size_t available = reference.size();
            if (available == 0) {
                break;
            }
            std::size_t distance = 0;
            const bool force_overlap = match_index % 2 == 0;
            if (force_overlap) {
                distance = 1 + random.below(std::min<std::size_t>(available, 32));
            } else if (local < available && random.below(3) != 0) {
                distance = local + 1 + random.below(available - local);
            } else {
                distance = 1 + random.below(std::min<std::size_t>(
                                    available, 65535));
            }
            distance = std::min<std::size_t>(distance, 65535);
            const std::size_t length =
                force_overlap ? 32 + random.below(512)
                              : (random.below(8) == 0
                                     ? 256 + random.below(4096)
                                     : 4 + random.below(252));
            builder.match(static_cast<std::uint16_t>(distance), length);
            append_reference(reference, distance, length);
            ++expected_matches;
            if (distance > local) {
                ++expected_cross_block;
            }
            if (distance < length) {
                ++expected_overlap;
            }
        }

        const std::size_t trailing = random.below(32);
        Bytes suffix;
        suffix.reserve(trailing);
        for (std::size_t index = 0; index < trailing; ++index) {
            suffix.push_back(static_cast<std::uint8_t>(random.next()));
        }
        builder.literals(suffix);
        reference.insert(reference.end(), suffix.begin(), suffix.end());

        const auto result = decoder.decode(builder.finish());
        CHECK(result.ok());
        if (!result.ok()) {
            std::cerr << "  generated block " << block_index
                      << " failed: " << blockcodec::error_name(result.error)
                      << "\n";
            break;
        }
        const auto actual = decoder.output();
        CHECK(actual.size() == reference.size() - start);
        CHECK(std::equal(actual.begin(), actual.end(), reference.begin() + start));
        CHECK_EQ(result.match_count, match_count);
    }

    CHECK_EQ(decoder.stats().blocks_ok, 320U);
    CHECK_EQ(decoder.stats().cross_block_matches, expected_cross_block);
    CHECK_EQ(decoder.stats().overlapping_matches, expected_overlap);
    CHECK(expected_matches > 500);
    CHECK(expected_cross_block > 200);
    CHECK(expected_overlap > 300);
}

void test_generated_out_of_bounds_corpus() {
    constexpr std::size_t kWindow = 1024;
    blockcodec::DecodeOptions options;
    options.window_size = kWindow;
    Decoder decoder(options);
    decoder.reset_stats();

    for (std::size_t case_index = 0; case_index < 600; ++case_index) {
        decoder.reset();
        const std::size_t prefix_length = case_index % 257;
        if (prefix_length != 0) {
            Bytes prefix(prefix_length);
            for (std::size_t index = 0; index < prefix.size(); ++index) {
                prefix[index] =
                    static_cast<std::uint8_t>(case_index * 17 + index);
            }
            const auto prefix_result =
                decoder.decode(block_with_literals(
                    std::string_view(reinterpret_cast<const char*>(prefix.data()),
                                     prefix.size())));
            CHECK(prefix_result.ok());
        }

        const std::size_t available = decoder.history_size();
        RawBlockBuilder builder;
        DecodeError expected_error = DecodeError::None;
        if (case_index % 2 == 0) {
            builder.match(static_cast<std::uint16_t>(available + 1), 4);
            expected_error = DecodeError::DistanceBeyondHistory;
        } else {
            builder.match(static_cast<std::uint16_t>(kWindow + 1), 4);
            expected_error = DecodeError::DistanceBeyondWindow;
        }

        const auto result = decoder.decode(builder.finish());
        CHECK(!result.ok());
        CHECK(result.error == expected_error);
        CHECK(decoder.output().empty());
        CHECK_EQ(decoder.history_size(), prefix_length);
    }
    CHECK_EQ(decoder.stats().blocks_rejected, 600U);
}

void test_random_malformed_inputs_are_memory_safe() {
    blockcodec::DecodeOptions options;
    options.max_block_input = 1024;
    options.max_block_output = 64U * 1024U;
    Decoder decoder(options);
    PseudoRandom random;

    for (std::size_t case_index = 0; case_index < 10000; ++case_index) {
        decoder.reset();
        Bytes block(random.below(513));
        for (std::uint8_t& value : block) {
            value = static_cast<std::uint8_t>(random.next());
        }
        const auto result = decoder.decode(block);
        if (result.ok()) {
            CHECK_EQ(result.output_bytes, decoder.output().size());
            CHECK_EQ(decoder.history_size(), result.output_bytes);
        } else {
            CHECK(decoder.output().empty());
            CHECK_EQ(decoder.history_size(), 0U);
        }
    }
}

void append_u32(Bytes& destination, std::uint32_t value) {
    destination.push_back(static_cast<std::uint8_t>(value & 0xffU));
    destination.push_back(static_cast<std::uint8_t>((value >> 8U) & 0xffU));
    destination.push_back(static_cast<std::uint8_t>((value >> 16U) & 0xffU));
    destination.push_back(static_cast<std::uint8_t>((value >> 24U) & 0xffU));
}

struct Frame {
    Bytes compressed;
    std::uint32_t declared_size;
};

Bytes make_container(std::span<const Frame> frames) {
    Bytes container{'B', 'L', 'K', '1'};
    for (const auto& frame : frames) {
        append_u32(container,
                   static_cast<std::uint32_t>(frame.compressed.size()));
        append_u32(container, frame.declared_size);
        container.insert(container.end(), frame.compressed.begin(),
                         frame.compressed.end());
    }
    append_u32(container, 0xffffffffU);
    return container;
}

std::string container_string(const Bytes& value) {
    return std::string(reinterpret_cast<const char*>(value.data()),
                       value.size());
}

void test_container_round_trip() {
    RawBlockBuilder second;
    second.match(4, 4);
    const std::vector<Bytes> blocks{
        block_with_literals("abcdefgh"),
        second.finish(),
    };
    std::ostringstream encoded;
    CHECK(blockcodec::write_container(encoded, blocks));

    std::istringstream input(encoded.str());
    std::ostringstream output;
    Decoder decoder;
    const auto report =
        blockcodec::decode_container(input, &output, decoder);
    CHECK(report.ok());
    CHECK(report.error == blockcodec::ContainerError::None);
    CHECK_EQ(report.frames, 2U);
    CHECK_EQ(report.accepted, 2U);
    CHECK_EQ(report.rejected, 0U);
    CHECK_EQ(output.str(), std::string("abcdefghefgh"));
}

void test_container_continues_from_last_good_block() {
    RawBlockBuilder bad;
    bad.literals(bytes("BAD")).match(100, 4);
    RawBlockBuilder next;
    next.match(4, 4);
    const std::array<Frame, 3> frames{{
        {block_with_literals("abcdefgh"), 8},
        {bad.finish(), 7},
        {next.finish(), 4},
    }};
    const auto container = make_container(frames);

    std::istringstream input(container_string(container));
    std::ostringstream output;
    Decoder decoder;
    const auto report =
        blockcodec::decode_container(input, &output, decoder);
    CHECK(!report.ok());
    CHECK(report.error == blockcodec::ContainerError::None);
    CHECK(report.last_decode_error == DecodeError::DistanceBeyondHistory);
    CHECK_EQ(report.frames, 3U);
    CHECK_EQ(report.accepted, 2U);
    CHECK_EQ(report.rejected, 1U);
    CHECK_EQ(output.str(), std::string("abcdefghefgh"));
    CHECK_EQ(decoder.history_size(), 12U);
}

void test_container_declared_size_does_not_pollute() {
    RawBlockBuilder next;
    next.match(4, 4);
    const std::array<Frame, 3> frames{{
        {block_with_literals("abcdefgh"), 8},
        {block_with_literals("WXYZ"), 3},
        {next.finish(), 4},
    }};
    const auto container = make_container(frames);

    std::istringstream input(container_string(container));
    std::ostringstream output;
    Decoder decoder;
    const auto report =
        blockcodec::decode_container(input, &output, decoder);
    CHECK_EQ(report.accepted, 2U);
    CHECK_EQ(report.rejected, 1U);
    CHECK(report.last_decode_error == DecodeError::DeclaredSizeMismatch);
    CHECK_EQ(output.str(), std::string("abcdefghefgh"));
}

void test_container_stop_on_bad_block() {
    RawBlockBuilder bad;
    bad.literals(bytes("BAD")).match(100, 4);
    const std::array<Frame, 2> frames{{
        {block_with_literals("abcdefgh"), 8},
        {bad.finish(), 7},
    }};
    const auto container = make_container(frames);
    std::istringstream input(container_string(container));
    std::ostringstream output;
    Decoder decoder;
    blockcodec::ContainerOptions options;
    options.continue_after_bad_block = false;
    const auto report =
        blockcodec::decode_container(input, &output, decoder, options);
    CHECK(report.stopped_on_bad_block);
    CHECK_EQ(report.frames, 2U);
    CHECK_EQ(report.accepted, 1U);
    CHECK_EQ(report.rejected, 1U);
    CHECK_EQ(output.str(), std::string("abcdefgh"));
}

void test_container_structural_errors() {
    {
        std::istringstream input("NOPE");
        Decoder decoder;
        const auto report =
            blockcodec::decode_container(input, nullptr, decoder);
        CHECK(report.error == blockcodec::ContainerError::BadMagic);
    }
    {
        std::istringstream input("BLK1");
        Decoder decoder;
        const auto report =
            blockcodec::decode_container(input, nullptr, decoder);
        CHECK(report.error == blockcodec::ContainerError::MissingEndMarker);
    }
    {
        Bytes truncated{'B', 'L', 'K', '1'};
        append_u32(truncated, 4);
        append_u32(truncated, 4);
        truncated.push_back('x');
        std::istringstream input(container_string(truncated));
        Decoder decoder;
        const auto report =
            blockcodec::decode_container(input, nullptr, decoder);
        CHECK(report.error == blockcodec::ContainerError::TruncatedPayload);
    }
}

int run_all() {
    test_literals_and_empty_block();
    test_overlapping_copy_within_block();
    test_cross_block_reference();
    test_cross_boundary_overlap();
    test_truncated_window_is_rejected();
    test_overlong_distance_is_rejected();
    test_block_local_mode_has_no_cross_block_history();
    test_bad_block_does_not_pollute_history();
    test_declared_size_is_checked_before_commit();
    test_validate_does_not_commit();
    test_malformed_sequences();
    test_limits();
    test_generated_legal_corpus();
    test_generated_out_of_bounds_corpus();
    test_random_malformed_inputs_are_memory_safe();
    test_container_round_trip();
    test_container_continues_from_last_good_block();
    test_container_declared_size_does_not_pollute();
    test_container_stop_on_bad_block();
    test_container_structural_errors();
    return failures;
}

}  // namespace

int main() {
    const int result = run_all();
    if (result == 0) {
        std::cout << "all decoder tests passed\n";
    } else {
        std::cerr << result << " test assertion(s) failed\n";
    }
    return result == 0 ? 0 : 1;
}
