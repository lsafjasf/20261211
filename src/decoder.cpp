#include "blockcodec/decoder.hpp"

#include <algorithm>
#include <cstring>
#include <stdexcept>
#include <utility>
#include <vector>

namespace blockcodec {

std::string_view error_name(DecodeError error) noexcept {
    switch (error) {
        case DecodeError::None: return "none";
        case DecodeError::MalformedToken: return "malformed_token";
        case DecodeError::LengthOverflow: return "length_overflow";
        case DecodeError::InputLimitExceeded: return "input_limit_exceeded";
        case DecodeError::TruncatedLiterals: return "truncated_literals";
        case DecodeError::TruncatedOffset: return "truncated_offset";
        case DecodeError::TruncatedMatchLength: return "truncated_match_length";
        case DecodeError::ZeroOffset: return "zero_offset";
        case DecodeError::DistanceBeyondWindow: return "distance_beyond_window";
        case DecodeError::DistanceBeyondHistory: return "distance_beyond_history";
        case DecodeError::OutputLimitExceeded: return "output_limit_exceeded";
        case DecodeError::DeclaredSizeMismatch: return "declared_size_mismatch";
    }
    return "unknown";
}

struct Decoder::Impl {
    explicit Impl(DecodeOptions requested) : options(requested) {
        if (options.window_size == 0 || options.window_size > 65536) {
            throw std::invalid_argument(
                "window_size must be in the range [1, 65536]");
        }
        if (options.max_block_output == 0 || options.max_block_input == 0) {
            throw std::invalid_argument("block limits must be non-zero");
        }
        history.reserve(options.window_size);
    }

    DecodeOptions options;
    std::vector<std::uint8_t> history;
    std::vector<std::uint8_t> scratch;
    DecodeStats stats;
    BlockResult last_result;

    [[nodiscard]] std::size_t history_available() const noexcept {
        return options.mode == ValidationMode::CrossBlock ? history.size() : 0;
    }

    static bool read_length(const std::uint8_t*& cursor,
                            const std::uint8_t* end, std::size_t base,
                            DecodeError truncated_error, std::size_t& value,
                            DecodeError& error) {
        value = base;
        while (true) {
            if (cursor == end) {
                error = truncated_error;
                return false;
            }
            const std::size_t extra = *cursor++;
            if (value > static_cast<std::size_t>(-1) - extra) {
                error = DecodeError::LengthOverflow;
                return false;
            }
            value += extra;
            if (extra != 255) {
                return true;
            }
        }
    }

    void copy_match(std::size_t distance, std::size_t length) {
        const std::size_t produced = scratch.size();
        const std::size_t required = produced + length;
        scratch.resize(required);
        std::uint8_t* const out = scratch.data();

        std::size_t copied = 0;
        if (distance > produced) {
            const std::size_t history_needed = distance - produced;
            const std::size_t from_history = std::min(length, history_needed);
            const std::size_t history_offset =
                history.size() - history_needed;
            std::memcpy(out + produced, history.data() + history_offset,
                        from_history);
            copied = from_history;
        }

        std::size_t cursor = produced + copied;
        if (cursor < required) {
            if (distance == 1) {
                std::memset(out + cursor, out[cursor - 1], required - cursor);
                return;
            }
            while (cursor < required) {
                const std::size_t chunk =
                    std::min(distance, required - cursor);
                std::memcpy(out + cursor, out + cursor - distance, chunk);
                cursor += chunk;
            }
        }
    }

    void append_history(std::span<const std::uint8_t> bytes) {
        if (options.mode != ValidationMode::CrossBlock || bytes.empty()) {
            return;
        }
        if (bytes.size() >= options.window_size) {
            history.assign(bytes.end() - options.window_size, bytes.end());
            return;
        }
        const std::size_t overflow =
            history.size() + bytes.size() > options.window_size
                ? history.size() + bytes.size() - options.window_size
                : 0;
        if (overflow != 0) {
            std::memmove(history.data(), history.data() + overflow,
                         history.size() - overflow);
            history.resize(history.size() - overflow);
        }
        history.insert(history.end(), bytes.begin(), bytes.end());
    }

    BlockResult run(std::span<const std::uint8_t> compressed, bool commit,
                    std::size_t expected_output) {
        BlockResult result;
        result.input_bytes = compressed.size();
        scratch.clear();
        last_result = result;
        ++stats.blocks_seen;
        stats.bytes_in += compressed.size();

        if (compressed.size() > options.max_block_input) {
            return reject(result, DecodeError::InputLimitExceeded);
        }

        const std::uint8_t* cursor = compressed.data();
        const std::uint8_t* const end =
            compressed.empty() ? cursor : cursor + compressed.size();
        while (cursor != end) {
            const std::uint8_t token = *cursor++;
            std::size_t literal_length = token >> 4U;
            if (literal_length == 15) {
                if (!read_length(cursor, end, literal_length,
                                 DecodeError::TruncatedLiterals,
                                 literal_length, result.error)) {
                    return reject(result, result.error);
                }
            }
            const std::size_t remaining_input =
                static_cast<std::size_t>(end - cursor);
            if (literal_length > remaining_input) {
                return reject(result, DecodeError::TruncatedLiterals);
            }
            if (literal_length >
                options.max_block_output - scratch.size()) {
                return reject(result, DecodeError::OutputLimitExceeded);
            }
            scratch.insert(scratch.end(), cursor, cursor + literal_length);
            cursor += literal_length;

            if (cursor == end) {
                break;
            }
            if (static_cast<std::size_t>(end - cursor) < 2) {
                return reject(result, DecodeError::TruncatedOffset);
            }
            const std::size_t distance =
                static_cast<std::size_t>(cursor[0]) |
                (static_cast<std::size_t>(cursor[1]) << 8U);
            cursor += 2;
            if (distance == 0) {
                return reject(result, DecodeError::ZeroOffset);
            }
            if (distance > options.window_size) {
                return reject(result, DecodeError::DistanceBeyondWindow);
            }

            std::size_t match_length = (token & 0x0fU) + 4U;
            if ((token & 0x0fU) == 15) {
                if (!read_length(cursor, end, match_length,
                                 DecodeError::TruncatedMatchLength,
                                 match_length, result.error)) {
                    return reject(result, result.error);
                }
            }
            const std::size_t local_history = scratch.size();
            const std::size_t available = local_history + history_available();
            if (distance > available) {
                return reject(result, DecodeError::DistanceBeyondHistory);
            }
            if (match_length > options.max_block_output - scratch.size()) {
                return reject(result, DecodeError::OutputLimitExceeded);
            }
            if (distance > local_history) {
                ++result.cross_block_matches;
                ++stats.cross_block_matches;
            }
            if (distance < match_length) {
                ++stats.overlapping_matches;
            }
            ++result.match_count;
            copy_match(distance, match_length);
        }

        constexpr std::size_t kNoExpectedOutput =
            static_cast<std::size_t>(-1);
        if (expected_output != kNoExpectedOutput &&
            scratch.size() != expected_output) {
            return reject(result, DecodeError::DeclaredSizeMismatch);
        }

        result.output_bytes = scratch.size();
        result.committed = commit;
        if (commit) {
            append_history(scratch);
            ++stats.blocks_ok;
            stats.bytes_out += scratch.size();
        }
        last_result = result;
        if (!commit) {
            scratch.clear();
        }
        return result;
    }

    BlockResult reject(BlockResult result, DecodeError error) {
        result.error = error;
        result.output_bytes = 0;
        result.committed = false;
        scratch.clear();
        ++stats.blocks_rejected;
        last_result = result;
        return result;
    }
};

Decoder::Decoder(DecodeOptions options)
    : impl_(std::make_unique<Impl>(options)) {}

Decoder::~Decoder() = default;
Decoder::Decoder(Decoder&&) noexcept = default;
Decoder& Decoder::operator=(Decoder&&) noexcept = default;

BlockResult Decoder::decode(std::span<const std::uint8_t> compressed) {
    return impl_->run(compressed, true, static_cast<std::size_t>(-1));
}

BlockResult Decoder::decode(std::span<const std::uint8_t> compressed,
                            std::size_t expected_output) {
    return impl_->run(compressed, true, expected_output);
}

BlockResult Decoder::validate(std::span<const std::uint8_t> compressed) {
    return impl_->run(compressed, false, static_cast<std::size_t>(-1));
}

BlockResult Decoder::validate(std::span<const std::uint8_t> compressed,
                              std::size_t expected_output) {
    return impl_->run(compressed, false, expected_output);
}

std::span<const std::uint8_t> Decoder::output() const noexcept {
    return impl_->scratch;
}

const DecodeOptions& Decoder::options() const noexcept {
    return impl_->options;
}

const DecodeStats& Decoder::stats() const noexcept {
    return impl_->stats;
}

std::size_t Decoder::history_size() const noexcept {
    return impl_->history.size();
}

void Decoder::reset() noexcept {
    impl_->history.clear();
    impl_->scratch.clear();
}

void Decoder::reset_stats() noexcept {
    impl_->stats = {};
}

}  // namespace blockcodec
