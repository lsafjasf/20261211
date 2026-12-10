#include "blockcodec/container.hpp"

#include <array>
#include <cstring>
#include <limits>

namespace blockcodec {
namespace {

constexpr std::array<char, 4> kMagic{'B', 'L', 'K', '1'};
constexpr std::uint32_t kEndMarker = 0xffffffffU;

std::uint32_t load_le32(const std::uint8_t* bytes) {
    return static_cast<std::uint32_t>(bytes[0]) |
           (static_cast<std::uint32_t>(bytes[1]) << 8U) |
           (static_cast<std::uint32_t>(bytes[2]) << 16U) |
           (static_cast<std::uint32_t>(bytes[3]) << 24U);
}

void store_le32(std::uint8_t* bytes, std::uint32_t value) {
    bytes[0] = static_cast<std::uint8_t>(value & 0xffU);
    bytes[1] = static_cast<std::uint8_t>((value >> 8U) & 0xffU);
    bytes[2] = static_cast<std::uint8_t>((value >> 16U) & 0xffU);
    bytes[3] = static_cast<std::uint8_t>((value >> 24U) & 0xffU);
}

bool read_exact(std::istream& input, std::uint8_t* destination,
                std::size_t size) {
    input.read(reinterpret_cast<char*>(destination),
               static_cast<std::streamsize>(size));
    return input.gcount() == static_cast<std::streamsize>(size);
}

bool write_exact(std::ostream& output, const std::uint8_t* source,
                 std::size_t size) {
    output.write(reinterpret_cast<const char*>(source),
                 static_cast<std::streamsize>(size));
    return static_cast<bool>(output);
}

}  // namespace

std::string_view container_error_name(ContainerError error) noexcept {
    switch (error) {
        case ContainerError::None: return "none";
        case ContainerError::BadMagic: return "bad_magic";
        case ContainerError::TruncatedHeader: return "truncated_header";
        case ContainerError::TruncatedPayload: return "truncated_payload";
        case ContainerError::FrameTooLarge: return "frame_too_large";
        case ContainerError::MissingEndMarker: return "missing_end_marker";
        case ContainerError::OutputError: return "output_error";
    }
    return "unknown";
}

ContainerReport decode_container(std::istream& input, std::ostream* output,
                                 Decoder& decoder,
                                 ContainerOptions options) {
    ContainerReport report;
    std::array<std::uint8_t, 4> header{};

    if (!read_exact(input, header.data(), header.size())) {
        report.error = ContainerError::BadMagic;
        return report;
    }
    report.bytes_read += header.size();
    if (std::memcmp(header.data(), kMagic.data(), kMagic.size()) != 0) {
        report.error = ContainerError::BadMagic;
        return report;
    }

    while (true) {
        if (!read_exact(input, header.data(), header.size())) {
            report.error = ContainerError::MissingEndMarker;
            return report;
        }
        report.bytes_read += header.size();
        const std::uint32_t compressed_size = load_le32(header.data());
        if (compressed_size == kEndMarker) {
            return report;
        }
        if (compressed_size > decoder.options().max_block_input) {
            report.error = ContainerError::FrameTooLarge;
            return report;
        }

        if (!read_exact(input, header.data(), header.size())) {
            report.error = ContainerError::TruncatedHeader;
            return report;
        }
        report.bytes_read += header.size();
        const std::uint32_t decoded_size = load_le32(header.data());

        std::vector<std::uint8_t> payload(compressed_size);
        if (!payload.empty() &&
            !read_exact(input, payload.data(), payload.size())) {
            report.error = ContainerError::TruncatedPayload;
            return report;
        }
        report.bytes_read += payload.size();
        ++report.frames;

        const BlockResult result = decoder.decode(payload, decoded_size);
        if (!result.ok()) {
            ++report.rejected;
            report.last_decode_error = result.error;
            if (!options.continue_after_bad_block) {
                report.stopped_on_bad_block = true;
                return report;
            }
            continue;
        }

        ++report.accepted;
        report.bytes_written += result.output_bytes;
        if (output != nullptr && !options.validate_only &&
            !write_exact(*output, decoder.output().data(),
                         decoder.output().size())) {
            report.error = ContainerError::OutputError;
            return report;
        }
    }
}

bool write_container(std::ostream& output,
                     std::span<const std::vector<std::uint8_t>> blocks) {
    Decoder decoder;
    std::vector<std::uint32_t> decoded_sizes;
    decoded_sizes.reserve(blocks.size());
    for (const auto& block : blocks) {
        const BlockResult result = decoder.decode(block);
        if (!result.ok() ||
            result.output_bytes > std::numeric_limits<std::uint32_t>::max() ||
            block.size() > std::numeric_limits<std::uint32_t>::max()) {
            return false;
        }
        decoded_sizes.push_back(
            static_cast<std::uint32_t>(result.output_bytes));
    }

    if (!write_exact(output,
                     reinterpret_cast<const std::uint8_t*>(kMagic.data()),
                     kMagic.size())) {
        return false;
    }
    std::array<std::uint8_t, 4> word{};
    for (std::size_t index = 0; index < blocks.size(); ++index) {
        store_le32(word.data(),
                   static_cast<std::uint32_t>(blocks[index].size()));
        if (!write_exact(output, word.data(), word.size())) {
            return false;
        }
        store_le32(word.data(), decoded_sizes[index]);
        if (!write_exact(output, word.data(), word.size()) ||
            !write_exact(output, blocks[index].data(), blocks[index].size())) {
            return false;
        }
    }
    store_le32(word.data(), kEndMarker);
    return write_exact(output, word.data(), word.size());
}

}  // namespace blockcodec
