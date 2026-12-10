#include "palette_codec.h"

#include <algorithm>
#include <atomic>
#include <cstdint>
#include <cstring>
#include <iostream>
#include <memory>
#include <random>
#include <string>
#include <thread>
#include <vector>

namespace pc = palette_codec;

namespace {

int g_failures = 0;
std::atomic<uint64_t> g_legal_pixels{0};
std::atomic<uint64_t> g_legal_mismatches{0};
std::atomic<uint64_t> g_invalid_cases{0};
std::atomic<uint64_t> g_invalid_rejected{0};
std::atomic<uint64_t> g_concurrent_pixels{0};

#define CHECK(condition)                                                     \
  do {                                                                       \
    if (!(condition)) {                                                      \
      std::cerr << __FILE__ << ":" << __LINE__ << ": CHECK failed: "         \
                << #condition << "\n";                                       \
      ++g_failures;                                                          \
      return false;                                                          \
    }                                                                        \
  } while (false)

pc::Color ColorFor(uint32_t palette_id, uint32_t index) {
  return {static_cast<uint8_t>(palette_id),
          static_cast<uint8_t>(index >> 8),
          static_cast<uint8_t>(index), 0xFF};
}

std::vector<pc::Color> MakeColors(uint32_t palette_id, uint32_t count) {
  std::vector<pc::Color> colors;
  colors.reserve(count);
  for (uint32_t i = 0; i < count; ++i) {
    colors.push_back(ColorFor(palette_id, i));
  }
  return colors;
}

std::shared_ptr<const pc::Palette> MakePalette(uint32_t id, uint32_t version,
                                               uint8_t width,
                                               uint32_t color_count) {
  pc::Error error;
  auto palette = pc::Palette::Create(id, version, pc::kColorSpaceVersion,
                                     width, MakeColors(id, color_count), &error);
  if (palette == nullptr) {
    std::cerr << "palette creation failed: " << error.message << "\n";
  }
  return palette;
}

std::shared_ptr<const pc::Palette> MakeVersionedPalette(uint32_t id,
                                                        uint32_t version,
                                                        uint8_t width,
                                                        uint32_t color_count) {
  std::vector<pc::Color> colors;
  colors.reserve(color_count);
  for (uint32_t i = 0; i < color_count; ++i) {
    colors.push_back({static_cast<uint8_t>(version),
                      static_cast<uint8_t>(version >> 8),
                      static_cast<uint8_t>(i), 0xFF});
  }
  pc::Error error;
  auto palette = pc::Palette::Create(id, version, pc::kColorSpaceVersion, width,
                                     std::move(colors), &error);
  if (palette == nullptr) {
    std::cerr << "versioned palette creation failed: " << error.message << "\n";
  }
  return palette;
}

std::vector<uint8_t> PackIndices(const std::vector<uint32_t>& indices,
                                 uint8_t width) {
  std::vector<uint8_t> packed;
  packed.reserve((indices.size() * width + 7) / 8);
  uint64_t buffer = 0;
  unsigned bits = 0;
  for (uint32_t index : indices) {
    buffer = (buffer << width) | index;
    bits += width;
    while (bits >= 8) {
      const unsigned shift = bits - 8;
      packed.push_back(static_cast<uint8_t>(buffer >> shift));
      bits = shift;
      buffer &= bits == 0 ? 0 : ((1ull << bits) - 1ull);
    }
  }
  if (bits != 0) {
    packed.push_back(static_cast<uint8_t>(buffer << (8 - bits)));
  }
  return packed;
}

bool DecodeWholeFrame(const pc::PaletteRegistry& registry,
                      const pc::FrameHeader& header,
                      const std::vector<uint8_t>& packed,
                      std::vector<pc::Color>* output,
                      pc::Error* error) {
  pc::StreamingDecoder decoder(registry);
  if (!decoder.BeginFrame(header, error)) {
    return false;
  }
  size_t written = 0;
  size_t consumed = 0;
  const bool decoded =
      decoder.DecodeChunk(packed.data(), packed.size(), output->data(),
                          output->size(), &written, &consumed, error);
  if (!decoded) {
    return false;
  }
  if (written != header.pixel_count || consumed != packed.size()) {
    if (error != nullptr) {
      error->code = pc::ErrorCode::kMalformedBitstream;
      error->message = "decoder did not consume the full frame";
    }
    return false;
  }
  return decoder.FinishFrame(error);
}

bool TestPaletteValidation() {
  pc::Error error;
  CHECK(pc::Palette::Create(1, 1, 99, 8, MakeColors(1, 2), &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kInvalidColorSpaceVersion);
  CHECK(pc::Palette::Create(1, 1, 1, 0, MakeColors(1, 2), &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kInvalidIndexWidth);
  CHECK(pc::Palette::Create(1, 1, 1, 17, MakeColors(1, 2), &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kInvalidIndexWidth);
  CHECK(pc::Palette::Create(1, 0, 1, 8, MakeColors(1, 2), &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kInvalidPaletteVersion);
  CHECK(pc::Palette::Create(1, 1, 1, 1, MakeColors(1, 3), &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kInvalidPaletteSize);
  CHECK(pc::Palette::Create(1, 1, 1, 8, {}, &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kInvalidPaletteSize);

  std::vector<pc::Color> duplicate = {{1, 2, 3, 4}, {5, 6, 7, 8},
                                      {1, 2, 3, 4}};
  CHECK(pc::Palette::Create(1, 1, 1, 8, duplicate, &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kDuplicateColor);
  CHECK(pc::Palette::Create(1, 1, 1, 16, MakeColors(1, 65536), &error) !=
        nullptr);
  return true;
}

bool TestLegalPixelsRestoreExactly() {
  const uint8_t widths[] = {1, 2, 4, 8, 12, 16};
  uint64_t total_pixels = 0;
  uint64_t mismatches = 0;
  for (uint8_t width : widths) {
    const uint32_t color_count = 1u << width;
    auto palette = MakePalette(10 + width, 1, width, color_count);
    CHECK(palette != nullptr);
    pc::PaletteRegistry registry;
    CHECK(registry.Publish(palette) != nullptr);

    std::vector<uint32_t> indices;
    if (width <= 8) {
      for (uint32_t i = 0; i < 20000; ++i) {
        indices.push_back(i % color_count);
      }
    } else {
      indices.resize(color_count);
      for (uint32_t i = 0; i < color_count; ++i) {
        indices[i] = i;
      }
    }
    std::vector<uint8_t> packed = PackIndices(indices, width);
    pc::FrameHeader header{palette->id(), palette->version(), width,
                           static_cast<uint32_t>(indices.size())};
    std::vector<pc::Color> output(indices.size());
    pc::Error error;
    CHECK(DecodeWholeFrame(registry, header, packed, &output, &error));
    for (size_t i = 0; i < indices.size(); ++i) {
      total_pixels++;
      if (output[i] != palette->colors()[indices[i]]) {
        mismatches++;
        g_legal_mismatches.fetch_add(1);
      }
    }
    g_legal_pixels.fetch_add(indices.size());
  }
  CHECK(mismatches == 0);
  CHECK(total_pixels > 0);
  return true;
}

bool TestInvalidIndexesAreRejected() {
  const uint8_t widths[] = {1, 2, 4, 8, 12, 16};
  uint64_t rejected = 0;
  uint64_t accepted = 0;
  for (uint8_t width : widths) {
    const uint32_t capacity = 1u << width;
    const uint32_t valid_count = std::max(1u, capacity / 2u);
    auto palette = MakePalette(80 + width, 1, width, valid_count);
    CHECK(palette != nullptr);
    pc::PaletteRegistry registry;
    CHECK(registry.Publish(palette) != nullptr);

    std::vector<uint32_t> invalid_values;
    if (capacity <= 256) {
      for (uint32_t value = valid_count; value < capacity; ++value) {
        invalid_values.push_back(value);
      }
    } else {
      invalid_values.push_back(valid_count);
      invalid_values.push_back(capacity - 1);
      for (uint32_t i = 1; i <= 32; ++i) {
        invalid_values.push_back(
            valid_count + i * 997u % (capacity - valid_count));
      }
    }
    const uint32_t positions[] = {0, 1, 63, 127};
    for (uint32_t invalid_index : invalid_values) {
      for (uint32_t position : positions) {
        g_invalid_cases.fetch_add(1);
        std::vector<uint32_t> indices(128, 0);
        indices[position] = invalid_index;
        std::vector<uint8_t> packed = PackIndices(indices, width);
        pc::FrameHeader header{palette->id(), palette->version(), width,
                               static_cast<uint32_t>(indices.size())};
        std::vector<pc::Color> output(indices.size());
        pc::Error error;
        if (DecodeWholeFrame(registry, header, packed, &output, &error)) {
          accepted++;
        } else if (error.code == pc::ErrorCode::kInvalidIndex) {
          rejected++;
          g_invalid_rejected.fetch_add(1);
        }
      }
    }
  }
  CHECK(rejected > 500);
  CHECK(accepted == 0);
  return true;
}

bool TestChunkBoundariesAndPadding() {
  constexpr uint8_t kWidth = 12;
  auto palette = MakePalette(123, 9, kWidth, 1u << kWidth);
  CHECK(palette != nullptr);
  pc::PaletteRegistry registry;
  CHECK(registry.Publish(palette) != nullptr);

  std::vector<uint32_t> indices(10003);
  uint32_t state = 0x12345678u;
  for (uint32_t& index : indices) {
    state = state * 1664525u + 1013904223u;
    index = state & ((1u << kWidth) - 1u);
  }
  const std::vector<uint8_t> packed = PackIndices(indices, kWidth);
  pc::FrameHeader header{palette->id(), palette->version(), kWidth,
                         static_cast<uint32_t>(indices.size())};
  pc::StreamingDecoder decoder(registry);
  pc::Error error;
  CHECK(decoder.BeginFrame(header, &error));
  std::vector<pc::Color> output(indices.size());
  size_t offset = 0;
  size_t written_total = 0;
  uint32_t chunk_state = 7;
  while (offset < packed.size()) {
    chunk_state = chunk_state * 1103515245u + 12345u;
    const size_t chunk = std::min<size_t>(1 + chunk_state % 13,
                                          packed.size() - offset);
    size_t written = 0;
    size_t consumed = 0;
    CHECK(decoder.DecodeChunk(packed.data() + offset, chunk,
                              output.data() + written_total,
                              output.size() - written_total, &written,
                              &consumed, &error));
    CHECK(consumed == chunk);
    offset += consumed;
    written_total += written;
  }
  CHECK(decoder.FinishFrame(&error));
  CHECK(written_total == indices.size());
  for (size_t i = 0; i < indices.size(); ++i) {
    CHECK(output[i] == palette->colors()[indices[i]]);
  }

  CHECK(!decoder.BeginFrame(
      {palette->id(), palette->version(), 8,
       static_cast<uint32_t>(indices.size())},
      &error));
  CHECK(error.code == pc::ErrorCode::kIndexWidthMismatch);
  CHECK(!decoder.BeginFrame({999, 1, kWidth, 1}, &error));
  CHECK(error.code == pc::ErrorCode::kPaletteNotFound);
  CHECK(!decoder.BeginFrame({palette->id(), 10, kWidth, 1}, &error));
  CHECK(error.code == pc::ErrorCode::kPaletteVersionMismatch);
  return true;
}

bool TestInvalidFramesAreRejected() {
  auto palette = MakePalette(33, 1, 8, 4);
  CHECK(palette != nullptr);
  pc::PaletteRegistry registry;
  CHECK(registry.Publish(palette) != nullptr);
  pc::Error error;

  pc::StreamingDecoder incomplete(registry);
  CHECK(incomplete.BeginFrame({33, 1, 8, 10}, &error));
  std::vector<pc::Color> output(10);
  size_t written = 0;
  size_t consumed = 0;
  CHECK(incomplete.DecodeChunk(nullptr, 0, output.data(), output.size(),
                               &written, &consumed, &error));
  CHECK(!incomplete.FinishFrame(&error));
  CHECK(error.code == pc::ErrorCode::kFrameIncomplete);

  pc::StreamingDecoder too_many(registry);
  CHECK(too_many.BeginFrame({33, 1, 8, 10}, &error));
  std::vector<uint8_t> eleven(11, 0);
  CHECK(!too_many.DecodeChunk(eleven.data(), eleven.size(), output.data(),
                              output.size(), &written, &consumed, &error));
  CHECK(error.code == pc::ErrorCode::kMalformedBitstream);

  auto one_bit = MakePalette(44, 1, 1, 2);
  CHECK(one_bit != nullptr);
  pc::PaletteRegistry one_bit_registry;
  CHECK(one_bit_registry.Publish(one_bit) != nullptr);
  pc::StreamingDecoder dirty_padding(one_bit_registry);
  CHECK(dirty_padding.BeginFrame({44, 1, 1, 1}, &error));
  const uint8_t dirty = 0x81;
  std::vector<pc::Color> one_pixel(1);
  CHECK(dirty_padding.DecodeChunk(&dirty, 1, one_pixel.data(), 1, &written,
                                  &consumed, &error));
  CHECK(written == 1);
  CHECK(!dirty_padding.FinishFrame(&error));
  CHECK(error.code == pc::ErrorCode::kMalformedBitstream);
  return true;
}

bool TestOutputCanResumeAfterCapacityLimit() {
  auto palette = MakePalette(55, 1, 8, 4);
  CHECK(palette != nullptr);
  pc::PaletteRegistry registry;
  CHECK(registry.Publish(palette) != nullptr);
  const std::vector<uint32_t> indices = {0, 1, 2, 3, 0, 1, 2, 3, 0, 1};
  const std::vector<uint8_t> packed = PackIndices(indices, 8);
  pc::StreamingDecoder decoder(registry);
  pc::Error error;
  CHECK(decoder.BeginFrame({55, 1, 8, 10}, &error));

  std::vector<pc::Color> output(10);
  size_t written = 0;
  size_t consumed = 0;
  CHECK(!decoder.DecodeChunk(packed.data(), 2, output.data(), 1, &written,
                             &consumed, &error));
  CHECK(error.code == pc::ErrorCode::kOutputTooSmall);
  CHECK(written == 1);
  CHECK(consumed == 2);
  CHECK(decoder.DecodeChunk(packed.data() + consumed, packed.size() - consumed,
                            output.data() + written, output.size() - written,
                            &written, &consumed, &error));
  CHECK(written == 9);
  CHECK(consumed == 8);
  CHECK(decoder.FinishFrame(&error));
  for (size_t i = 0; i < indices.size(); ++i) {
    CHECK(output[i] == palette->colors()[indices[i]]);
  }
  return true;
}

bool TestRegistryVersionsAndDuplicates() {
  auto first = MakePalette(7, 1, 8, 256);
  auto second = MakePalette(8, 1, 8, 256);
  CHECK(first != nullptr && second != nullptr);
  pc::PaletteRegistry registry;
  pc::Error error;

  CHECK(registry.Publish(first, &error) == first);
  CHECK(registry.PinActive(&error) == first);
  CHECK(registry.Pin(7, 1, &error) == first);
  CHECK(!registry.Pin(7, 2, &error));
  CHECK(error.code == pc::ErrorCode::kPaletteVersionMismatch);
  CHECK(!registry.Pin(99, 1, &error));
  CHECK(error.code == pc::ErrorCode::kPaletteNotFound);
  CHECK(registry.Publish(second, &error) == second);
  CHECK(registry.PinActive(&error) == first);
  CHECK(registry.MakeActive(8, 1, &error));
  CHECK(registry.PinActive(&error) == second);
  CHECK(!registry.MakeActive(7, 2, &error));
  CHECK(error.code == pc::ErrorCode::kPaletteVersionMismatch);

  auto conflicting = pc::Palette::Create(
      7, 1, pc::kColorSpaceVersion, 8,
      {{9, 9, 9, 9}, {1, 2, 3, 4}}, &error);
  CHECK(conflicting != nullptr);
  CHECK(registry.Publish(conflicting, &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kDuplicatePaletteId);
  CHECK(registry.Publish(first, &error) == first);
  CHECK(registry.Size() == 2);

  auto revised = pc::Palette::Create(
      8, 2, pc::kColorSpaceVersion, 8,
      {{10, 10, 10, 10}, {20, 20, 20, 20}}, &error);
  CHECK(revised != nullptr);
  CHECK(registry.Publish(revised, &error) == revised);
  CHECK(registry.PinActive(&error) == revised);
  CHECK(registry.Pin(8, 1, &error) == nullptr);
  CHECK(error.code == pc::ErrorCode::kPaletteVersionMismatch);
  return true;
}

bool TestStrictStreamRoundTripAndTamperRejection() {
  auto palette1 = MakePalette(1, 1, 8, 4);
  auto palette2 = MakePalette(2, 1, 8, 4);
  CHECK(palette1 != nullptr && palette2 != nullptr);
  const std::vector<uint32_t> indices = {0, 1, 2, 3, 3, 2, 1, 0,
                                         0, 1, 2, 3, 3, 2, 1, 0};
  const std::vector<uint8_t> packed = PackIndices(indices, 8);
  const std::vector<pc::FrameHeader> frames = {{1, 1, 8, 16}, {2, 1, 8, 16}};
  const std::vector<std::vector<uint8_t>> packed_frames = {packed, packed};
  pc::Error error;
  pc::EncodedStream encoded =
      pc::EncodeStream({palette1, palette2}, frames, packed_frames, &error);
  CHECK(error.code == pc::ErrorCode::kNone);
  CHECK(encoded.bytes.size() > 16);
  CHECK(encoded.frame_count == 2);

  std::vector<pc::Color> decoded;
  uint64_t frame_count = 0;
  CHECK(pc::DecodeStream(encoded.bytes, &decoded, &error, &frame_count));
  CHECK(frame_count == 2);
  CHECK(decoded.size() == 32);
  for (size_t f = 0; f < frames.size(); ++f) {
    const auto& palette = f == 0 ? palette1 : palette2;
    for (size_t i = 0; i < indices.size(); ++i) {
      CHECK(decoded[f * indices.size() + i] == palette->colors()[indices[i]]);
    }
  }

  auto revision = MakeVersionedPalette(1, 2, 8, 4);
  CHECK(revision != nullptr);
  pc::EncodedStream versioned = pc::EncodeStream(
      {palette1, revision}, {{1, 1, 8, 16}, {1, 2, 8, 16}},
      {packed, packed}, &error);
  CHECK(error.code == pc::ErrorCode::kNone);
  std::vector<pc::Color> versioned_pixels;
  CHECK(pc::DecodeStream(versioned.bytes, &versioned_pixels, &error));
  CHECK(versioned_pixels.size() == 32);
  for (size_t i = 0; i < indices.size(); ++i) {
    CHECK(versioned_pixels[i] == palette1->colors()[indices[i]]);
    CHECK(versioned_pixels[16 + i] == revision->colors()[indices[i]]);
  }

  std::vector<pc::Color> sentinel = {{1, 2, 3, 4}};
  std::vector<uint8_t> bad_version = encoded.bytes;
  bad_version[4] = 99;
  CHECK(!pc::DecodeStream(bad_version, &sentinel, &error));
  CHECK(error.code == pc::ErrorCode::kInvalidColorSpaceVersion);
  CHECK(sentinel.size() == 1 && sentinel[0] == pc::Color({1, 2, 3, 4}));

  std::vector<uint8_t> bad_width = encoded.bytes;
  bad_width[5] = 17;
  CHECK(!pc::DecodeStream(bad_width, &sentinel, &error));
  CHECK(error.code == pc::ErrorCode::kInvalidIndexWidth);

  std::vector<uint8_t> duplicate_palette = encoded.bytes;
  const size_t palette1_size = 16 + 4 * sizeof(pc::Color);
  const size_t palette2_offset = 16 + palette1_size;
  duplicate_palette[palette2_offset] = 1;
  duplicate_palette[palette2_offset + 1] = 0;
  duplicate_palette[palette2_offset + 2] = 0;
  duplicate_palette[palette2_offset + 3] = 0;
  CHECK(!pc::DecodeStream(duplicate_palette, &sentinel, &error));
  CHECK(error.code == pc::ErrorCode::kDuplicatePaletteId);

  std::vector<uint8_t> duplicate_color = encoded.bytes;
  const size_t colors_offset = 16 + 16;
  std::memcpy(duplicate_color.data() + colors_offset + sizeof(pc::Color),
              duplicate_color.data() + colors_offset, sizeof(pc::Color));
  CHECK(!pc::DecodeStream(duplicate_color, &sentinel, &error));
  CHECK(error.code == pc::ErrorCode::kDuplicateColor);

  std::vector<uint8_t> bad_index = encoded.bytes;
  const size_t payload_offset = 16 + 2 * palette1_size + 20;
  CHECK(payload_offset < bad_index.size());
  bad_index[payload_offset] = 200;
  CHECK(!pc::DecodeStream(bad_index, &sentinel, &error));
  CHECK(error.code == pc::ErrorCode::kInvalidIndex);
  CHECK(sentinel.size() == 1);

  std::vector<uint8_t> truncated = encoded.bytes;
  truncated.pop_back();
  CHECK(!pc::DecodeStream(truncated, &sentinel, &error));
  CHECK(error.code == pc::ErrorCode::kMalformedBitstream);
  std::vector<uint8_t> trailing = encoded.bytes;
  trailing.push_back(0);
  CHECK(!pc::DecodeStream(trailing, &sentinel, &error));
  CHECK(error.code == pc::ErrorCode::kMalformedBitstream);

  std::vector<std::vector<uint8_t>> bad_length = {std::vector<uint8_t>(15, 0),
                                                   packed};
  CHECK(pc::EncodeStream({palette1, palette2}, frames, bad_length, &error)
            .bytes.empty());
  CHECK(pc::EncodeStream({palette1, palette1},
                         {{1, 1, 8, 16}, {1, 1, 8, 16}}, {packed, packed},
                         &error)
            .bytes.empty());
  return true;
}

bool TestConcurrentDecodeAndActiveSwitching() {
  auto palette1 = MakePalette(1, 1, 8, 256);
  auto palette2 = MakePalette(2, 1, 8, 256);
  CHECK(palette1 != nullptr && palette2 != nullptr);
  pc::PaletteRegistry registry;
  CHECK(registry.Publish(palette1) != nullptr);
  CHECK(registry.Publish(palette2) != nullptr);

  std::vector<uint32_t> indices(256);
  for (uint32_t i = 0; i < indices.size(); ++i) {
    indices[i] = i;
  }
  const std::vector<uint8_t> packed = PackIndices(indices, 8);
  std::atomic<bool> failed{false};
  std::atomic<uint64_t> decoded_pixels{0};

  std::vector<std::thread> readers;
  for (int thread_id = 0; thread_id < 4; ++thread_id) {
    readers.emplace_back([&, thread_id] {
      const bool first = (thread_id % 2) == 0;
      const auto expected = first ? palette1 : palette2;
      pc::StreamingDecoder decoder(registry);
      std::vector<pc::Color> output(256);
      for (int iteration = 0; iteration < 4000; ++iteration) {
        pc::Error error;
        size_t written = 0;
        size_t consumed = 0;
        if (!decoder.BeginFrame({expected->id(), expected->version(), 8, 256},
                                &error) ||
            !decoder.DecodeChunk(packed.data(), packed.size(), output.data(),
                                 output.size(), &written, &consumed, &error) ||
            !decoder.FinishFrame(&error) || written != 256) {
          failed = true;
          return;
        }
        for (size_t i = 0; i < output.size(); ++i) {
          if (output[i] != expected->colors()[i]) {
            failed = true;
            return;
          }
        }
        decoded_pixels += output.size();
        g_concurrent_pixels.fetch_add(output.size());
      }
    });
  }

  for (int i = 0; i < 30000; ++i) {
    pc::Error error;
    const bool first = (i & 1) == 0;
    if (!registry.MakeActive(first ? palette1->id() : palette2->id(), 1,
                             &error)) {
      failed = true;
      break;
    }
  }
  for (auto& thread : readers) {
    thread.join();
  }
  CHECK(!failed.load());
  CHECK(decoded_pixels.load() > 0);
  return true;
}

bool TestConcurrentDecodeAndVersionReplacement() {
  auto initial = MakeVersionedPalette(9, 1, 8, 256);
  CHECK(initial != nullptr);
  pc::PaletteRegistry registry;
  CHECK(registry.Publish(initial) != nullptr);

  std::vector<uint32_t> indices(128);
  for (uint32_t i = 0; i < indices.size(); ++i) {
    indices[i] = i;
  }
  const std::vector<uint8_t> packed = PackIndices(indices, 8);
  std::atomic<bool> stop{false};
  std::atomic<bool> failed{false};
  std::atomic<uint64_t> decoded_pixels{0};
  std::atomic<uint32_t> versions_observed{0};

  std::vector<std::thread> readers;
  for (int thread_id = 0; thread_id < 4; ++thread_id) {
    readers.emplace_back([&] {
      std::vector<pc::Color> output(indices.size());
      uint32_t last_version = 0;
      while (!stop.load(std::memory_order_acquire)) {
        pc::Error error;
        auto snapshot = registry.PinActive(&error);
        if (snapshot == nullptr) {
          failed = true;
          return;
        }
        pc::StreamingDecoder decoder(registry, snapshot);
        size_t written = 0;
        size_t consumed = 0;
        if (!decoder.BeginFrame({snapshot->id(), snapshot->version(), 8,
                                 static_cast<uint32_t>(indices.size())},
                                &error) ||
            !decoder.DecodeChunk(packed.data(), packed.size(), output.data(),
                                 output.size(), &written, &consumed, &error) ||
            !decoder.FinishFrame(&error) || written != indices.size()) {
          failed = true;
          return;
        }
        for (size_t i = 0; i < output.size(); ++i) {
          if (output[i] != snapshot->colors()[indices[i]]) {
            failed = true;
            return;
          }
        }
        if (snapshot->version() != last_version) {
          last_version = snapshot->version();
          versions_observed.fetch_add(1, std::memory_order_relaxed);
        }
        decoded_pixels += output.size();
        g_concurrent_pixels.fetch_add(output.size());
      }
    });
  }

  for (uint32_t version = 2; version <= 3000; ++version) {
    auto palette = MakeVersionedPalette(9, version, 8, 256);
    pc::Error error;
    if (palette == nullptr || registry.Publish(palette, &error) == nullptr) {
      failed = true;
      break;
    }
  }
  stop.store(true, std::memory_order_release);
  for (auto& thread : readers) {
    thread.join();
  }
  CHECK(!failed.load());
  CHECK(versions_observed.load() > 1);
  CHECK(decoded_pixels.load() > 0);
  return true;
}

}  // namespace

int main() {
  struct Test {
    const char* name;
    bool (*run)();
  };
  const Test tests[] = {
      {"palette validation", TestPaletteValidation},
      {"legal pixel restoration", TestLegalPixelsRestoreExactly},
      {"invalid index rejection", TestInvalidIndexesAreRejected},
      {"chunk boundaries and padding", TestChunkBoundariesAndPadding},
      {"invalid frame rejection", TestInvalidFramesAreRejected},
      {"output capacity resume", TestOutputCanResumeAfterCapacityLimit},
      {"registry versions and duplicates", TestRegistryVersionsAndDuplicates},
      {"strict stream codec", TestStrictStreamRoundTripAndTamperRejection},
      {"concurrent active switching", TestConcurrentDecodeAndActiveSwitching},
      {"concurrent version replacement",
       TestConcurrentDecodeAndVersionReplacement},
  };

  for (const Test& test : tests) {
    const int before = g_failures;
    std::cout << "[ RUN      ] " << test.name << "\n";
    test.run();
    if (g_failures == before) {
      std::cout << "[       OK ] " << test.name << "\n";
    } else {
      std::cout << "[  FAILED  ] " << test.name << "\n";
    }
  }
  std::cout << "metrics: legal_pixels=" << g_legal_pixels.load()
            << " legal_mismatches=" << g_legal_mismatches.load()
            << " invalid_rejected=" << g_invalid_rejected.load() << "/"
            << g_invalid_cases.load()
            << " concurrent_pixels_checked=" << g_concurrent_pixels.load()
            << "\n";
  if (g_failures == 0) {
    std::cout << "All tests passed.\n";
    return 0;
  }
  std::cerr << g_failures << " checks failed.\n";
  return 1;
}
