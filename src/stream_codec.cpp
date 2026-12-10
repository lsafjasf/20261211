#include "palette_codec.h"

#include "detail.h"

#include <algorithm>
#include <cstring>
#include <iterator>
#include <limits>
#include <new>
#include <unordered_set>

namespace palette_codec {
namespace {

constexpr uint8_t kMagic[4] = {'P', 'L', 'T', '1'};
constexpr uint16_t kReserved = 0;

void PutU16(std::vector<uint8_t>* out, uint16_t value) {
  out->push_back(static_cast<uint8_t>(value));
  out->push_back(static_cast<uint8_t>(value >> 8));
}

void PutU32(std::vector<uint8_t>* out, uint32_t value) {
  out->push_back(static_cast<uint8_t>(value));
  out->push_back(static_cast<uint8_t>(value >> 8));
  out->push_back(static_cast<uint8_t>(value >> 16));
  out->push_back(static_cast<uint8_t>(value >> 24));
}

void PutColor(std::vector<uint8_t>* out, const Color& color) {
  out->insert(out->end(), color.begin(), color.end());
}

class Reader final {
 public:
  Reader(const uint8_t* data, size_t size) : data_(data), size_(size) {}

  bool ReadU8(uint8_t* value) {
    if (position_ >= size_) {
      return false;
    }
    *value = data_[position_++];
    return true;
  }

  bool ReadU16(uint16_t* value) {
    if (size_ - position_ < 2) {
      return false;
    }
    *value = static_cast<uint16_t>(data_[position_]) |
             static_cast<uint16_t>(data_[position_ + 1] << 8);
    position_ += 2;
    return true;
  }

  bool ReadU32(uint32_t* value) {
    if (size_ - position_ < 4) {
      return false;
    }
    *value = static_cast<uint32_t>(data_[position_]) |
             (static_cast<uint32_t>(data_[position_ + 1]) << 8) |
             (static_cast<uint32_t>(data_[position_ + 2]) << 16) |
             (static_cast<uint32_t>(data_[position_ + 3]) << 24);
    position_ += 4;
    return true;
  }

  bool ReadBytes(size_t count, const uint8_t** bytes) {
    if (count > size_ - position_) {
      return false;
    }
    *bytes = data_ + position_;
    position_ += count;
    return true;
  }

  size_t remaining() const { return size_ - position_; }

 private:
  const uint8_t* data_;
  size_t size_;
  size_t position_ = 0;
};

bool EncodeFail(Error* error, const char* message,
                ErrorCode code = ErrorCode::kMalformedBitstream) {
  return detail::Fail(error, code, message);
}

uint64_t PaletteKey(PaletteId id, PaletteVersion version) noexcept {
  return (static_cast<uint64_t>(id) << 32) | version;
}

}  // namespace

EncodedStream EncodeStream(
    const std::vector<std::shared_ptr<const Palette>>& palettes,
    const std::vector<FrameHeader>& frames,
    const std::vector<std::vector<uint8_t>>& packed_frames, Error* error) {
  detail::ClearError(error);
  EncodedStream result;
  if (palettes.empty() || palettes.size() > std::numeric_limits<uint32_t>::max() ||
      frames.size() > std::numeric_limits<uint32_t>::max() ||
      frames.size() != packed_frames.size()) {
    EncodeFail(error, "invalid palette/frame collection size");
    return result;
  }

  if (palettes.front() == nullptr) {
    EncodeFail(error, "null palette");
    return result;
  }
  const uint8_t stream_width = palettes.front()->index_width();
  std::unordered_set<uint64_t> seen_keys;
  for (const auto& palette : palettes) {
    if (palette == nullptr || palette->index_width() != stream_width ||
        !seen_keys.insert(PaletteKey(palette->id(), palette->version()))
             .second) {
      EncodeFail(error, "invalid, duplicate, or mixed-width palette",
                 ErrorCode::kDuplicatePaletteId);
      return result;
    }
  }

  for (size_t i = 0; i < frames.size(); ++i) {
    const FrameHeader& frame = frames[i];
    if (frame.index_width != stream_width ||
        packed_frames[i].size() !=
            detail::PackedBytesForPixels(frame.pixel_count, frame.index_width)) {
      EncodeFail(error, "frame header or packed length is inconsistent",
                 ErrorCode::kMalformedBitstream);
      return result;
    }
    const auto palette = std::find_if(
        palettes.begin(), palettes.end(), [&](const auto& candidate) {
          return candidate->id() == frame.palette_id &&
                 candidate->version() == frame.palette_version;
        });
    if (palette == palettes.end()) {
      EncodeFail(error, "frame references an unknown palette",
                 ErrorCode::kPaletteNotFound);
      return result;
    }
  }

  uint64_t total_pixels = 0;
  for (const FrameHeader& frame : frames) {
    total_pixels += frame.pixel_count;
  }
  result.palette_count = static_cast<uint32_t>(palettes.size());
  result.frame_count = static_cast<uint32_t>(frames.size());
  result.pixel_count = total_pixels;

  size_t estimated = 16 + palettes.size() * 16 + frames.size() * 20;
  for (const auto& palette : palettes) {
    estimated += palette->colors().size() * 4;
  }
  for (const auto& packed : packed_frames) {
    estimated += packed.size();
  }
  result.bytes.reserve(estimated);
  result.bytes.insert(result.bytes.end(), std::begin(kMagic), std::end(kMagic));
  result.bytes.push_back(kColorSpaceVersion);
  result.bytes.push_back(stream_width);
  PutU16(&result.bytes, kReserved);
  PutU32(&result.bytes, result.palette_count);
  PutU32(&result.bytes, result.frame_count);

  for (const auto& palette : palettes) {
    PutU32(&result.bytes, palette->id());
    PutU32(&result.bytes, palette->version());
    result.bytes.push_back(palette->color_space_version());
    result.bytes.push_back(palette->index_width());
    PutU16(&result.bytes, kReserved);
    PutU32(&result.bytes, static_cast<uint32_t>(palette->colors().size()));
    for (const Color& color : palette->colors()) {
      PutColor(&result.bytes, color);
    }
  }

  for (size_t i = 0; i < frames.size(); ++i) {
    const FrameHeader& frame = frames[i];
    PutU32(&result.bytes, frame.palette_id);
    PutU32(&result.bytes, frame.palette_version);
    result.bytes.push_back(frame.index_width);
    result.bytes.push_back(0);
    PutU16(&result.bytes, kReserved);
    PutU32(&result.bytes, frame.pixel_count);
    PutU32(&result.bytes, static_cast<uint32_t>(packed_frames[i].size()));
    result.bytes.insert(result.bytes.end(), packed_frames[i].begin(),
                        packed_frames[i].end());
  }
  return result;
}

bool DecodeStream(const std::vector<uint8_t>& stream, std::vector<Color>* pixels,
                  Error* error, uint64_t* frame_count) {
  detail::ClearError(error);
  if (pixels == nullptr) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "null pixel output");
  }
  if (frame_count != nullptr) {
    *frame_count = 0;
  }

  Reader reader(stream.data(), stream.size());
  const uint8_t* magic = nullptr;
  uint8_t color_space_version = 0;
  uint8_t stream_width = 0;
  uint16_t reserved = 0;
  uint32_t palette_count = 0;
  uint32_t declared_frame_count = 0;
  if (!reader.ReadBytes(sizeof(kMagic), &magic) ||
      std::memcmp(magic, kMagic, sizeof(kMagic)) != 0 ||
      !reader.ReadU8(&color_space_version) ||
      !reader.ReadU8(&stream_width) || !reader.ReadU16(&reserved) ||
      !reader.ReadU32(&palette_count) ||
      !reader.ReadU32(&declared_frame_count)) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "truncated or invalid stream header");
  }
  if (color_space_version != kColorSpaceVersion) {
    return detail::Fail(error, ErrorCode::kInvalidColorSpaceVersion,
                        "unsupported stream color space version");
  }
  if (stream_width < kMinIndexWidth || stream_width > kMaxIndexWidth) {
    return detail::Fail(error, ErrorCode::kInvalidIndexWidth,
                        "invalid stream index width");
  }
  if (reserved != kReserved || palette_count == 0 ||
      palette_count > reader.remaining() / 20u) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "invalid stream counts or reserved bits");
  }

  PaletteRegistry registry;
  std::unordered_set<uint64_t> seen_keys;
  std::unordered_map<uint64_t, std::shared_ptr<const Palette>> palettes_by_key;
  for (uint32_t i = 0; i < palette_count; ++i) {
    uint32_t id = 0;
    uint32_t version = 0;
    uint8_t palette_version = 0;
    uint8_t width = 0;
    uint16_t palette_reserved = 0;
    uint32_t color_count = 0;
    if (!reader.ReadU32(&id) || !reader.ReadU32(&version) ||
        !reader.ReadU8(&palette_version) || !reader.ReadU8(&width) ||
        !reader.ReadU16(&palette_reserved) ||
        !reader.ReadU32(&color_count)) {
      return detail::Fail(error, ErrorCode::kMalformedBitstream,
                          "truncated palette header");
    }
    if (palette_version != kColorSpaceVersion) {
      return detail::Fail(error, ErrorCode::kInvalidColorSpaceVersion,
                          "palette color space version mismatch");
    }
    if (width != stream_width) {
      return detail::Fail(error, ErrorCode::kIndexWidthMismatch,
                          "palette index width differs from stream");
    }
    if (palette_reserved != kReserved || color_count == 0 ||
        color_count > (1u << width) ||
        color_count > reader.remaining() / sizeof(Color)) {
      return detail::Fail(error, ErrorCode::kInvalidPaletteSize,
                          "invalid palette size or reserved bits");
    }
    std::vector<Color> colors(color_count);
    const uint8_t* color_bytes = nullptr;
    if (!reader.ReadBytes(color_count * sizeof(Color), &color_bytes)) {
      return detail::Fail(error, ErrorCode::kMalformedBitstream,
                          "truncated palette colors");
    }
    for (uint32_t c = 0; c < color_count; ++c) {
      std::memcpy(colors[c].data(), color_bytes + c * sizeof(Color),
                  sizeof(Color));
    }
    auto palette =
        Palette::Create(id, version, palette_version, width, std::move(colors),
                        error);
    if (palette == nullptr) {
      return false;
    }
    if (!seen_keys.insert(PaletteKey(id, version)).second) {
      return detail::Fail(error, ErrorCode::kDuplicatePaletteId,
                          "stream defines the same palette version twice");
    }
    palettes_by_key.emplace(PaletteKey(id, version), palette);
    if (registry.Publish(palette, error) == nullptr) {
      return false;
    }
  }

  struct FrameMeta {
    FrameHeader header;
    const uint8_t* packed = nullptr;
  };
  if (declared_frame_count > reader.remaining() / 20u) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "invalid frame count");
  }
  std::vector<FrameMeta> frame_meta;
  frame_meta.reserve(declared_frame_count);
  uint64_t total_pixels = 0;
  for (uint32_t i = 0; i < declared_frame_count; ++i) {
    FrameMeta meta;
    uint8_t reserved_byte = 0;
    uint32_t packed_bytes = 0;
    if (!reader.ReadU32(&meta.header.palette_id) ||
        !reader.ReadU32(&meta.header.palette_version) ||
        !reader.ReadU8(&meta.header.index_width) ||
        !reader.ReadU8(&reserved_byte) || !reader.ReadU16(&reserved) ||
        !reader.ReadU32(&meta.header.pixel_count) ||
        !reader.ReadU32(&packed_bytes)) {
      return detail::Fail(error, ErrorCode::kMalformedBitstream,
                          "truncated frame header");
    }
    if (meta.header.index_width != stream_width) {
      return detail::Fail(error, ErrorCode::kIndexWidthMismatch,
                          "frame index width differs from stream");
    }
    if (reserved_byte != 0 || reserved != kReserved) {
      return detail::Fail(error, ErrorCode::kMalformedBitstream,
                          "frame reserved bits are not zero");
    }
    if (packed_bytes !=
        detail::PackedBytesForPixels(meta.header.pixel_count,
                                     meta.header.index_width)) {
      return detail::Fail(error, ErrorCode::kMalformedBitstream,
                          "frame packed length is inconsistent");
    }
    if (!reader.ReadBytes(packed_bytes, &meta.packed)) {
      return detail::Fail(error, ErrorCode::kMalformedBitstream,
                          "truncated frame payload");
    }
    if (total_pixels >
        std::numeric_limits<uint64_t>::max() - meta.header.pixel_count) {
      return detail::Fail(error, ErrorCode::kInvalidPaletteSize,
                          "pixel count overflow");
    }
    total_pixels += meta.header.pixel_count;
    frame_meta.push_back(meta);
  }
  if (reader.remaining() != 0) {
    return detail::Fail(error, ErrorCode::kMalformedBitstream,
                        "trailing bytes after the last frame");
  }

  const uint64_t max_output_pixels = kMemoryBudgetBytes / sizeof(Color);
  if (total_pixels > max_output_pixels ||
      total_pixels > std::numeric_limits<size_t>::max() - pixels->size()) {
    return detail::Fail(error, ErrorCode::kOutputTooSmall,
                        "decoded output would exceed the 96 MB budget");
  }
  const size_t old_size = pixels->size();
  try {
    pixels->resize(old_size + static_cast<size_t>(total_pixels));
  } catch (const std::bad_alloc&) {
    return detail::Fail(error, ErrorCode::kOutputTooSmall,
                        "pixel allocation failed");
  }

  Color* output = pixels->data() + old_size;
  for (const FrameMeta& meta : frame_meta) {
    auto palette_it = palettes_by_key.find(
        PaletteKey(meta.header.palette_id, meta.header.palette_version));
    if (palette_it == palettes_by_key.end()) {
      pixels->resize(old_size);
      return detail::Fail(error, ErrorCode::kPaletteNotFound,
                          "frame references an unknown palette version");
    }
    StreamingDecoder decoder(registry, palette_it->second);
    size_t written = 0;
    size_t consumed = 0;
    if (!decoder.BeginFrame(meta.header, error) ||
        !decoder.DecodeChunk(
            meta.packed,
            detail::PackedBytesForPixels(meta.header.pixel_count,
                                         meta.header.index_width),
            output, meta.header.pixel_count, &written, &consumed, error) ||
        written != meta.header.pixel_count ||
        !decoder.FinishFrame(error)) {
      pixels->resize(old_size);
      return false;
    }
    output += meta.header.pixel_count;
  }
  if (frame_count != nullptr) {
    *frame_count = declared_frame_count;
  }
  return true;
}

}  // namespace palette_codec
