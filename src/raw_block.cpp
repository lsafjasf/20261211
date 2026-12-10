#include "blockcodec/raw_block.hpp"

#include <algorithm>
#include <stdexcept>

namespace blockcodec {

RawBlockBuilder& RawBlockBuilder::literals(
    std::span<const std::uint8_t> bytes) {
    pending_literals_.insert(pending_literals_.end(), bytes.begin(), bytes.end());
    return *this;
}

RawBlockBuilder& RawBlockBuilder::match(std::uint16_t distance,
                                        std::size_t length) {
    if (length < 4) {
        throw std::invalid_argument("LZ4 match length must be at least 4");
    }
    emit_sequence(distance, length);
    return *this;
}

RawBlockBuilder& RawBlockBuilder::sequence(
    std::span<const std::uint8_t> literals, std::uint16_t distance,
    std::size_t length) {
    this->literals(literals);
    return match(distance, length);
}

void RawBlockBuilder::emit_length(std::vector<std::uint8_t>& out,
                                  std::size_t extra_length) {
    while (extra_length >= 255) {
        out.push_back(255);
        extra_length -= 255;
    }
    out.push_back(static_cast<std::uint8_t>(extra_length));
}

void RawBlockBuilder::emit_sequence(std::uint16_t distance,
                                    std::size_t match_length) {
    const std::size_t literal_length = pending_literals_.size();
    const std::size_t encoded_match_length = match_length - 4;
    const std::uint8_t token =
        static_cast<std::uint8_t>((std::min<std::size_t>(literal_length, 15)
                                   << 4) |
                                  std::min<std::size_t>(encoded_match_length, 15));
    encoded_.push_back(token);
    if (literal_length >= 15) {
        emit_length(encoded_, literal_length - 15);
    }
    encoded_.insert(encoded_.end(), pending_literals_.begin(),
                    pending_literals_.end());
    pending_literals_.clear();

    encoded_.push_back(static_cast<std::uint8_t>(distance & 0xffU));
    encoded_.push_back(static_cast<std::uint8_t>((distance >> 8U) & 0xffU));
    if (encoded_match_length >= 15) {
        emit_length(encoded_, encoded_match_length - 15);
    }
}

std::vector<std::uint8_t> RawBlockBuilder::finish() {
    if (!pending_literals_.empty()) {
        const std::size_t literal_length = pending_literals_.size();
        encoded_.push_back(
            static_cast<std::uint8_t>(std::min<std::size_t>(literal_length, 15)
                                      << 4));
        if (literal_length >= 15) {
            emit_length(encoded_, literal_length - 15);
        }
        encoded_.insert(encoded_.end(), pending_literals_.begin(),
                        pending_literals_.end());
        pending_literals_.clear();
    } else if (!encoded_.empty()) {
        encoded_.push_back(0);
    }
    return std::move(encoded_);
}

}  // namespace blockcodec
