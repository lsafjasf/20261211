#pragma once

#include <cstddef>
#include <cstdint>
#include <memory>
#include <span>
#include <string_view>

namespace blockcodec {

enum class ValidationMode : std::uint8_t {
    BlockLocal,
    CrossBlock,
};

enum class DecodeError : std::uint8_t {
    None = 0,
    MalformedToken,
    LengthOverflow,
    InputLimitExceeded,
    TruncatedLiterals,
    TruncatedOffset,
    TruncatedMatchLength,
    ZeroOffset,
    DistanceBeyondWindow,
    DistanceBeyondHistory,
    OutputLimitExceeded,
    DeclaredSizeMismatch,
};

std::string_view error_name(DecodeError error) noexcept;

struct DecodeOptions {
    ValidationMode mode = ValidationMode::CrossBlock;
    std::size_t window_size = 64U * 1024U;
    std::size_t max_block_output = 32U * 1024U * 1024U;
    std::size_t max_block_input = 32U * 1024U * 1024U;
};

struct BlockResult {
    DecodeError error = DecodeError::None;
    std::size_t input_bytes = 0;
    std::size_t output_bytes = 0;
    std::size_t match_count = 0;
    std::size_t cross_block_matches = 0;
    bool committed = false;

    [[nodiscard]] bool ok() const noexcept { return error == DecodeError::None; }
    explicit operator bool() const noexcept { return ok(); }
};

struct DecodeStats {
    std::uint64_t blocks_seen = 0;
    std::uint64_t blocks_ok = 0;
    std::uint64_t blocks_rejected = 0;
    std::uint64_t bytes_in = 0;
    std::uint64_t bytes_out = 0;
    std::uint64_t cross_block_matches = 0;
    std::uint64_t overlapping_matches = 0;
};

class Decoder {
public:
    explicit Decoder(DecodeOptions options = {});
    ~Decoder();

    Decoder(const Decoder&) = delete;
    Decoder& operator=(const Decoder&) = delete;
    Decoder(Decoder&&) noexcept;
    Decoder& operator=(Decoder&&) noexcept;

    // Decodes one raw LZ4 block. The operation is transactional: only a
    // fully validated block is committed to the cross-block history.
    BlockResult decode(std::span<const std::uint8_t> compressed);
    BlockResult decode(std::span<const std::uint8_t> compressed,
                       std::size_t expected_output);

    // Runs the same checks without committing output or history.
    BlockResult validate(std::span<const std::uint8_t> compressed);
    BlockResult validate(std::span<const std::uint8_t> compressed,
                         std::size_t expected_output);

    // Bytes produced by the latest successful decode(). The view is valid
    // until the next decode(), validate(), reset(), or destruction.
    [[nodiscard]] std::span<const std::uint8_t> output() const noexcept;

    [[nodiscard]] const DecodeOptions& options() const noexcept;
    [[nodiscard]] const DecodeStats& stats() const noexcept;
    [[nodiscard]] std::size_t history_size() const noexcept;

    // Drops history but keeps cumulative statistics.
    void reset() noexcept;
    void reset_stats() noexcept;

private:
    struct Impl;
    std::unique_ptr<Impl> impl_;
};

}  // namespace blockcodec

