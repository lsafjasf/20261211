#pragma once

#include <array>
#include <cstddef>
#include <cstdint>
#include <memory>
#include <shared_mutex>
#include <string>
#include <unordered_map>
#include <vector>

namespace palette_codec {

constexpr uint8_t kColorSpaceVersion = 1;
constexpr uint8_t kMinIndexWidth = 1;
constexpr uint8_t kMaxIndexWidth = 16;
constexpr uint32_t kMaxPaletteColors = 1u << kMaxIndexWidth;
constexpr uint64_t kMemoryBudgetBytes = 96ull * 1024ull * 1024ull;

using Color = std::array<uint8_t, 4>;
using PaletteId = uint32_t;
using PaletteVersion = uint32_t;

enum class ErrorCode : uint8_t {
  kNone = 0,
  kInvalidColorSpaceVersion,
  kInvalidIndexWidth,
  kInvalidPaletteSize,
  kDuplicateColor,
  kDuplicatePaletteId,
  kInvalidPaletteVersion,
  kPaletteNotFound,
  kPaletteVersionMismatch,
  kIndexWidthMismatch,
  kInvalidIndex,
  kMalformedBitstream,
  kFrameIncomplete,
  kOutputTooSmall,
};

struct Error {
  ErrorCode code = ErrorCode::kNone;
  std::string message;

  explicit operator bool() const { return code != ErrorCode::kNone; }
};

const char* ErrorCodeName(ErrorCode code) noexcept;

class Palette final {
 public:
  static std::shared_ptr<const Palette> Create(
      PaletteId id, PaletteVersion version, uint8_t color_space_version,
      uint8_t index_width, std::vector<Color> colors, Error* error = nullptr);

  PaletteId id() const noexcept { return id_; }
  PaletteVersion version() const noexcept { return version_; }
  uint8_t color_space_version() const noexcept { return color_space_version_; }
  uint8_t index_width() const noexcept { return index_width_; }
  uint32_t index_capacity() const noexcept { return index_capacity_; }
  const std::vector<Color>& colors() const noexcept { return colors_; }

 private:
  Palette(PaletteId id, PaletteVersion version, uint8_t color_space_version,
          uint8_t index_width, uint32_t index_capacity,
          std::vector<Color> colors);

  PaletteId id_;
  PaletteVersion version_;
  uint8_t color_space_version_;
  uint8_t index_width_;
  uint32_t index_capacity_;
  std::vector<Color> colors_;
};

// Publishes immutable palettes. A frame pins the exact id/version it started
// with, so a concurrent revision change cannot alter colors mid-frame.
class PaletteRegistry final {
 public:
  std::shared_ptr<const Palette> Publish(std::shared_ptr<const Palette> palette,
                                         Error* error = nullptr);
  std::shared_ptr<const Palette> Pin(PaletteId id, PaletteVersion version,
                                     Error* error = nullptr) const;
  std::shared_ptr<const Palette> PinActive(Error* error = nullptr) const;
  bool MakeActive(PaletteId id, PaletteVersion version, Error* error = nullptr);
  size_t Size() const;

 private:
  mutable std::shared_mutex mutex_;
  std::unordered_map<PaletteId, std::shared_ptr<const Palette>> palettes_;
  std::shared_ptr<const Palette> active_;
};

struct FrameHeader {
  PaletteId palette_id = 0;
  PaletteVersion palette_version = 0;
  uint8_t index_width = 0;
  uint32_t pixel_count = 0;
};

// A decoder is single-owner. Multiple decoders may share one registry and may
// run concurrently with Publish/MakeActive calls.
class StreamingDecoder final {
 public:
  explicit StreamingDecoder(const PaletteRegistry& registry,
                            std::shared_ptr<const Palette> pinned_palette =
                                nullptr);

  bool BeginFrame(const FrameHeader& header, Error* error = nullptr);
  bool DecodeChunk(const uint8_t* packed_indices, size_t byte_count,
                   Color* output, size_t output_capacity,
                   size_t* pixels_written, size_t* bytes_consumed = nullptr,
                   Error* error = nullptr);
  bool FinishFrame(Error* error = nullptr);

  bool in_frame() const noexcept { return in_frame_; }
  uint32_t pixels_decoded() const noexcept { return pixels_decoded_; }
  std::shared_ptr<const Palette> palette() const noexcept { return palette_; }

 private:
  const PaletteRegistry* registry_;
  std::shared_ptr<const Palette> pinned_palette_;
  std::shared_ptr<const Palette> palette_;
  FrameHeader header_;
  uint32_t pixels_decoded_ = 0;
  size_t input_bytes_ = 0;
  size_t expected_packed_bytes_ = 0;
  uint64_t bit_buffer_ = 0;
  unsigned bit_count_ = 0;
  bool in_frame_ = false;
};

// Strict, atomic stream codec used by tests and the CLI. The binary format is
// documented in README.md.
struct EncodedStream {
  std::vector<uint8_t> bytes;
  uint32_t palette_count = 0;
  uint32_t frame_count = 0;
  uint64_t pixel_count = 0;
};

EncodedStream EncodeStream(const std::vector<std::shared_ptr<const Palette>>& palettes,
                           const std::vector<FrameHeader>& frames,
                           const std::vector<std::vector<uint8_t>>& packed_frames,
                           Error* error = nullptr);

bool DecodeStream(const std::vector<uint8_t>& stream,
                  std::vector<Color>* pixels, Error* error = nullptr,
                  uint64_t* frame_count = nullptr);

}  // namespace palette_codec
