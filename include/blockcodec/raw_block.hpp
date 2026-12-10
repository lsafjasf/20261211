#pragma once

#include <cstddef>
#include <cstdint>
#include <span>
#include <vector>

namespace blockcodec {

// Small helper for producing raw LZ4 block sequences in tests and tools.
// It deliberately does not choose matches; callers specify each reference.
class RawBlockBuilder {
public:
    RawBlockBuilder& literals(std::span<const std::uint8_t> bytes);
    RawBlockBuilder& match(std::uint16_t distance, std::size_t length);
    RawBlockBuilder& sequence(std::span<const std::uint8_t> literals,
                              std::uint16_t distance, std::size_t length);

    // Emits the mandatory trailing literal sequence.
    std::vector<std::uint8_t> finish();

private:
    void emit_sequence(std::uint16_t distance, std::size_t match_length);
    static void emit_length(std::vector<std::uint8_t>& out,
                            std::size_t extra_length);

    std::vector<std::uint8_t> encoded_;
    std::vector<std::uint8_t> pending_literals_;
};

}  // namespace blockcodec
