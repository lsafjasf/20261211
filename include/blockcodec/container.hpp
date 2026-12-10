#pragma once

#include "blockcodec/decoder.hpp"

#include <cstddef>
#include <cstdint>
#include <istream>
#include <ostream>
#include <span>
#include <string_view>
#include <vector>

namespace blockcodec {

enum class ContainerError : std::uint8_t {
    None = 0,
    BadMagic,
    TruncatedHeader,
    TruncatedPayload,
    FrameTooLarge,
    MissingEndMarker,
    OutputError,
};

std::string_view container_error_name(ContainerError error) noexcept;

struct ContainerOptions {
    bool continue_after_bad_block = true;
    bool validate_only = false;
};

struct ContainerReport {
    ContainerError error = ContainerError::None;
    DecodeError last_decode_error = DecodeError::None;
    std::uint64_t frames = 0;
    std::uint64_t accepted = 0;
    std::uint64_t rejected = 0;
    std::uint64_t bytes_read = 0;
    std::uint64_t bytes_written = 0;
    bool stopped_on_bad_block = false;

    [[nodiscard]] bool ok() const noexcept {
        return error == ContainerError::None && rejected == 0;
    }
};

// BLK1 container: magic, repeated [compressed_size, decoded_size, payload],
// then a 0xffffffff end marker. A rejected frame never emits output and never
// changes the decoder history, so the next frame is decoded against the last
// accepted block.
ContainerReport decode_container(std::istream& input, std::ostream* output,
                                 Decoder& decoder,
                                 ContainerOptions options = {});

// Writes a canonical container. Blocks are expected to be valid raw LZ4
// blocks; the declared decoded size is computed by decoding a temporary copy
// of the current history state.
bool write_container(std::ostream& output,
                     std::span<const std::vector<std::uint8_t>> blocks);

}  // namespace blockcodec
