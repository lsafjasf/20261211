#include "palette_codec.h"

#include "detail.h"

#include <algorithm>
#include <mutex>
#include <utility>

namespace palette_codec {
namespace {

uint32_t ColorKey(const Color& color) noexcept {
  return (static_cast<uint32_t>(color[0]) << 24) |
         (static_cast<uint32_t>(color[1]) << 16) |
         (static_cast<uint32_t>(color[2]) << 8) |
         static_cast<uint32_t>(color[3]);
}

bool ContainsDuplicateColor(const std::vector<Color>& colors) {
  std::vector<uint32_t> keys;
  keys.reserve(colors.size());
  for (const Color& color : colors) {
    keys.push_back(ColorKey(color));
  }
  std::sort(keys.begin(), keys.end());
  return std::adjacent_find(keys.begin(), keys.end()) != keys.end();
}

bool SamePalette(const Palette& left, const Palette& right) {
  return left.id() == right.id() && left.version() == right.version() &&
         left.color_space_version() == right.color_space_version() &&
         left.index_width() == right.index_width() &&
         left.colors() == right.colors();
}

}  // namespace

const char* ErrorCodeName(ErrorCode code) noexcept {
  switch (code) {
    case ErrorCode::kNone:
      return "ok";
    case ErrorCode::kInvalidColorSpaceVersion:
      return "invalid_color_space_version";
    case ErrorCode::kInvalidIndexWidth:
      return "invalid_index_width";
    case ErrorCode::kInvalidPaletteSize:
      return "invalid_palette_size";
    case ErrorCode::kDuplicateColor:
      return "duplicate_color";
    case ErrorCode::kDuplicatePaletteId:
      return "duplicate_palette_id";
    case ErrorCode::kInvalidPaletteVersion:
      return "invalid_palette_version";
    case ErrorCode::kPaletteNotFound:
      return "palette_not_found";
    case ErrorCode::kPaletteVersionMismatch:
      return "palette_version_mismatch";
    case ErrorCode::kIndexWidthMismatch:
      return "index_width_mismatch";
    case ErrorCode::kInvalidIndex:
      return "invalid_index";
    case ErrorCode::kMalformedBitstream:
      return "malformed_bitstream";
    case ErrorCode::kFrameIncomplete:
      return "frame_incomplete";
    case ErrorCode::kOutputTooSmall:
      return "output_too_small";
  }
  return "unknown";
}

Palette::Palette(PaletteId id, PaletteVersion version,
                 uint8_t color_space_version, uint8_t index_width,
                 uint32_t index_capacity, std::vector<Color> colors)
    : id_(id),
      version_(version),
      color_space_version_(color_space_version),
      index_width_(index_width),
      index_capacity_(index_capacity),
      colors_(std::move(colors)) {}

std::shared_ptr<const Palette> Palette::Create(
    PaletteId id, PaletteVersion version, uint8_t color_space_version,
    uint8_t index_width, std::vector<Color> colors, Error* error) {
  detail::ClearError(error);
  if (color_space_version != kColorSpaceVersion) {
    detail::Fail(error, ErrorCode::kInvalidColorSpaceVersion,
                 "unsupported color space version");
    return nullptr;
  }
  if (index_width < kMinIndexWidth || index_width > kMaxIndexWidth) {
    detail::Fail(error, ErrorCode::kInvalidIndexWidth,
                 "index width must be in [1, 16]");
    return nullptr;
  }
  if (version == 0) {
    detail::Fail(error, ErrorCode::kInvalidPaletteVersion,
                 "palette version must be non-zero");
    return nullptr;
  }
  const uint32_t capacity = 1u << index_width;
  if (colors.empty() || colors.size() > capacity) {
    detail::Fail(error, ErrorCode::kInvalidPaletteSize,
                 "palette size does not fit the declared index width");
    return nullptr;
  }
  if (ContainsDuplicateColor(colors)) {
    detail::Fail(error, ErrorCode::kDuplicateColor,
                 "palette contains duplicate RGBA colors");
    return nullptr;
  }
  return std::shared_ptr<const Palette>(
      new Palette(id, version, color_space_version, index_width, capacity,
                  std::move(colors)));
}

std::shared_ptr<const Palette> PaletteRegistry::Publish(
    std::shared_ptr<const Palette> palette, Error* error) {
  detail::ClearError(error);
  if (palette == nullptr) {
    detail::Fail(error, ErrorCode::kInvalidPaletteSize,
                 "cannot publish a null palette");
    return nullptr;
  }

  std::unique_lock<std::shared_mutex> lock(mutex_);
  const bool replaces_active =
      active_ != nullptr && active_->id() == palette->id();
  auto it = palettes_.find(palette->id());
  if (it != palettes_.end()) {
    const auto& existing = it->second;
    if (existing->version() == palette->version()) {
      if (SamePalette(*existing, *palette)) {
        return existing;
      }
      detail::Fail(error, ErrorCode::kDuplicatePaletteId,
                   "palette id/version already exists with different data");
      return nullptr;
    }
  }

  palettes_[palette->id()] = palette;
  if (active_ == nullptr || replaces_active) {
    active_ = palette;
  }
  return palette;
}

std::shared_ptr<const Palette> PaletteRegistry::Pin(
    PaletteId id, PaletteVersion version, Error* error) const {
  detail::ClearError(error);
  std::shared_lock<std::shared_mutex> lock(mutex_);
  auto it = palettes_.find(id);
  if (it == palettes_.end()) {
    detail::Fail(error, ErrorCode::kPaletteNotFound, "palette id not found");
    return nullptr;
  }
  if (it->second->version() != version) {
    detail::Fail(error, ErrorCode::kPaletteVersionMismatch,
                 "requested palette version is not current");
    return nullptr;
  }
  return it->second;
}

std::shared_ptr<const Palette> PaletteRegistry::PinActive(Error* error) const {
  detail::ClearError(error);
  std::shared_lock<std::shared_mutex> lock(mutex_);
  if (active_ == nullptr) {
    detail::Fail(error, ErrorCode::kPaletteNotFound, "no active palette");
    return nullptr;
  }
  return active_;
}

bool PaletteRegistry::MakeActive(PaletteId id, PaletteVersion version,
                                 Error* error) {
  detail::ClearError(error);
  std::unique_lock<std::shared_mutex> lock(mutex_);
  auto it = palettes_.find(id);
  if (it == palettes_.end()) {
    return detail::Fail(error, ErrorCode::kPaletteNotFound,
                        "palette id not found");
  }
  if (it->second->version() != version) {
    return detail::Fail(error, ErrorCode::kPaletteVersionMismatch,
                        "cannot activate a stale palette version");
  }
  active_ = it->second;
  return true;
}

size_t PaletteRegistry::Size() const {
  std::shared_lock<std::shared_mutex> lock(mutex_);
  return palettes_.size();
}

StreamingDecoder::StreamingDecoder(
    const PaletteRegistry& registry,
    std::shared_ptr<const Palette> pinned_palette)
    : registry_(&registry), pinned_palette_(std::move(pinned_palette)) {}

bool StreamingDecoder::BeginFrame(const FrameHeader& header, Error* error) {
  detail::ClearError(error);
  if (in_frame_) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "previous frame was not finished");
  }
  if (header.index_width < kMinIndexWidth ||
      header.index_width > kMaxIndexWidth) {
    return detail::Fail(error, ErrorCode::kInvalidIndexWidth,
                        "frame index width must be in [1, 16]");
  }

  std::shared_ptr<const Palette> palette;
  if (pinned_palette_ != nullptr) {
    if (pinned_palette_->id() != header.palette_id ||
        pinned_palette_->version() != header.palette_version) {
      return detail::Fail(error, ErrorCode::kPaletteVersionMismatch,
                          "frame does not match the pinned palette");
    }
    palette = pinned_palette_;
  } else {
    palette = registry_->Pin(header.palette_id, header.palette_version, error);
    if (palette == nullptr) {
      return false;
    }
  }
  if (palette->index_width() != header.index_width) {
    return detail::Fail(error, ErrorCode::kIndexWidthMismatch,
                        "frame and palette index widths differ");
  }

  header_ = header;
  palette_ = std::move(palette);
  pixels_decoded_ = 0;
  input_bytes_ = 0;
  expected_packed_bytes_ =
      detail::PackedBytesForPixels(header.pixel_count, header.index_width);
  bit_buffer_ = 0;
  bit_count_ = 0;
  in_frame_ = true;
  return true;
}

bool StreamingDecoder::DecodeChunk(const uint8_t* packed_indices,
                                   size_t byte_count, Color* output,
                                   size_t output_capacity,
                                   size_t* pixels_written,
                                   size_t* bytes_consumed, Error* error) {
  detail::ClearError(error);
  if (pixels_written != nullptr) {
    *pixels_written = 0;
  }
  if (bytes_consumed != nullptr) {
    *bytes_consumed = 0;
  }
  if (!in_frame_) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "DecodeChunk called outside a frame");
  }
  if (byte_count != 0 && packed_indices == nullptr) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "null packed index buffer");
  }
  if (output_capacity != 0 && output == nullptr) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "null output buffer");
  }
  if (byte_count > expected_packed_bytes_ - input_bytes_) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "frame contains more packed bytes than declared");
  }

  const uint32_t width = header_.index_width;
  const uint32_t mask = (1u << width) - 1u;
  const auto& colors = palette_->colors();
  size_t consumed = 0;
  size_t produced = 0;

  if (width == 8 && bit_count_ == 0 && colors.size() == 256) {
    const size_t remaining = header_.pixel_count - pixels_decoded_;
    const size_t target =
        std::min({remaining, byte_count, output_capacity});
    const uint8_t* __restrict__ source = packed_indices;
    Color* __restrict__ destination = output;
    const Color* __restrict__ table = colors.data();
    for (size_t i = 0; i < target; ++i) {
      destination[i] = table[source[i]];
    }
    consumed = target;
    produced = target;
    pixels_decoded_ += static_cast<uint32_t>(target);
    input_bytes_ += consumed;
    if (pixels_written != nullptr) {
      *pixels_written = produced;
    }
    if (bytes_consumed != nullptr) {
      *bytes_consumed = consumed;
    }
    if (pixels_decoded_ < header_.pixel_count &&
        produced == output_capacity) {
      return detail::Fail(error, ErrorCode::kOutputTooSmall,
                          "output capacity is too small for this chunk");
    }
    return true;
  }

  while (pixels_decoded_ < header_.pixel_count) {
    while (bit_count_ < width) {
      if (consumed == byte_count) {
        break;
      }
      bit_buffer_ = (bit_buffer_ << 8u) | packed_indices[consumed++];
      bit_count_ += 8;
    }
    if (bit_count_ < width) {
      break;
    }
    if (produced == output_capacity) {
      input_bytes_ += consumed;
      if (pixels_written != nullptr) {
        *pixels_written = produced;
      }
      if (bytes_consumed != nullptr) {
        *bytes_consumed = consumed;
      }
      return detail::Fail(error, ErrorCode::kOutputTooSmall,
                          "output capacity is too small for this chunk");
    }

    const unsigned shift = bit_count_ - width;
    const uint32_t index =
        static_cast<uint32_t>((bit_buffer_ >> shift) & mask);
    bit_count_ = shift;
    if (bit_count_ == 0) {
      bit_buffer_ = 0;
    } else {
      bit_buffer_ &= (1ull << bit_count_) - 1ull;
    }

    if (index >= colors.size()) {
      input_bytes_ += consumed;
      if (pixels_written != nullptr) {
        *pixels_written = produced;
      }
      if (bytes_consumed != nullptr) {
        *bytes_consumed = consumed;
      }
      return detail::Fail(error, ErrorCode::kInvalidIndex,
                          "palette index is outside the palette");
    }

    output[produced++] = colors[index];
    ++pixels_decoded_;
  }

  input_bytes_ += consumed;
  if (pixels_written != nullptr) {
    *pixels_written = produced;
  }
  if (bytes_consumed != nullptr) {
    *bytes_consumed = consumed;
  }
  return true;
}

bool StreamingDecoder::FinishFrame(Error* error) {
  detail::ClearError(error);
  if (!in_frame_) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "FinishFrame called outside a frame");
  }

  const bool complete = pixels_decoded_ == header_.pixel_count;
  const bool all_bytes_seen = input_bytes_ == expected_packed_bytes_;
  const bool padding_clean = bit_count_ <= 7 && bit_buffer_ == 0;
  in_frame_ = false;

  if (!complete) {
    return detail::Fail(error, ErrorCode::kFrameIncomplete,
                        "not all declared pixels were decoded");
  }
  if (!all_bytes_seen || !padding_clean) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "packed frame length or padding is invalid");
  }
  return true;
}

}  // namespace palette_codec
