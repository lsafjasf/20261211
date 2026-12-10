#pragma once

#include "palette_codec.h"

#include <cstddef>
#include <cstdint>
#include <utility>

namespace palette_codec::detail {

inline void ClearError(Error* error) {
  if (error != nullptr) {
    error->code = ErrorCode::kNone;
    error->message.clear();
  }
}

inline bool Fail(Error* error, ErrorCode code, const char* message) {
  if (error != nullptr) {
    error->code = code;
    error->message = message;
  }
  return false;
}

inline bool Fail(Error* error, ErrorCode code, std::string message) {
  if (error != nullptr) {
    error->code = code;
    error->message = std::move(message);
  }
  return false;
}

inline size_t PackedBytesForPixels(uint32_t pixel_count,
                                   uint8_t index_width) noexcept {
  const uint64_t bits =
      static_cast<uint64_t>(pixel_count) * static_cast<uint64_t>(index_width);
  return static_cast<size_t>((bits + 7u) / 8u);
}

}  // namespace palette_codec::detail
