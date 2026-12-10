#include "palette_codec.h"

#include <sys/resource.h>

#include <algorithm>
#include <array>
#include <chrono>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <iostream>
#include <memory>
#include <vector>

namespace pc = palette_codec;

namespace {

constexpr uint32_t kPixelCount = 1u << 20;
constexpr uint32_t kRepeats = 256;
constexpr double kMinimumThroughputRatio = 0.90;

double SecondsSince(std::chrono::steady_clock::time_point start) {
  const auto end = std::chrono::steady_clock::now();
  return std::chrono::duration<double>(end - start).count();
}

uint64_t Checksum(const std::vector<pc::Color>& colors) {
  uint64_t hash = 1469598103934665603ull;
  for (const auto& color : colors) {
    const uint32_t value =
        (static_cast<uint32_t>(color[0]) << 24) |
        (static_cast<uint32_t>(color[1]) << 16) |
        (static_cast<uint32_t>(color[2]) << 8) | color[3];
    hash ^= value;
    hash *= 1099511628211ull;
  }
  return hash;
}

uint64_t PeakResidentBytes() {
  std::FILE* status = std::fopen("/proc/self/status", "r");
  if (status != nullptr) {
    char line[256];
    while (std::fgets(line, sizeof(line), status) != nullptr) {
      unsigned long long kib = 0;
      if (std::sscanf(line, "VmHWM: %llu kB", &kib) == 1) {
        std::fclose(status);
        return static_cast<uint64_t>(kib) * 1024ull;
      }
    }
    std::fclose(status);
  }
  struct rusage usage {};
  if (getrusage(RUSAGE_SELF, &usage) != 0) {
    return 0;
  }
  return static_cast<uint64_t>(usage.ru_maxrss) * 1024ull;
}

}  // namespace

int main() {
  const auto colors = [] {
    std::vector<pc::Color> result(256);
    for (uint32_t i = 0; i < result.size(); ++i) {
      result[i] = {static_cast<uint8_t>(i), static_cast<uint8_t>(i ^ 0x5A),
                   static_cast<uint8_t>(255u - i), 0xFF};
    }
    return result;
  }();
  pc::Error error;
  auto palette =
      pc::Palette::Create(1, 1, pc::kColorSpaceVersion, 8, colors, &error);
  if (palette == nullptr) {
    std::cerr << "palette setup failed: " << error.message << "\n";
    return 1;
  }
  pc::PaletteRegistry registry;
  if (registry.Publish(palette, &error) == nullptr) {
    std::cerr << "registry setup failed: " << error.message << "\n";
    return 1;
  }

  std::vector<uint8_t> packed(kPixelCount);
  for (uint32_t i = 0; i < packed.size(); ++i) {
    packed[i] = static_cast<uint8_t>(i);
  }
  std::vector<pc::Color> safe_output(kPixelCount);
  std::vector<pc::Color> fast_output(kPixelCount);
  pc::StreamingDecoder decoder(registry);
  const pc::FrameHeader header{palette->id(), palette->version(), 8,
                               kPixelCount};

  auto run_safe = [&] {
    size_t written = 0;
    size_t consumed = 0;
    if (!decoder.BeginFrame(header, &error) ||
        !decoder.DecodeChunk(packed.data(), packed.size(), safe_output.data(),
                             safe_output.size(), &written, &consumed, &error) ||
        !decoder.FinishFrame(&error) || written != kPixelCount ||
        consumed != packed.size()) {
      std::cerr << "safe decode failed: " << pc::ErrorCodeName(error.code)
                << " " << error.message << "\n";
      return false;
    }
    return true;
  };
  auto run_fast = [&] {
    const auto& source = palette->colors();
    for (uint32_t i = 0; i < kPixelCount; ++i) {
      fast_output[i] = source[packed[i]];
    }
  };

  for (int i = 0; i < 3; ++i) {
    if (!run_safe()) {
      return 1;
    }
    run_fast();
  }
  if (std::memcmp(safe_output.data(), fast_output.data(),
                  safe_output.size() * sizeof(pc::Color)) != 0) {
    std::cerr << "safe and baseline outputs differ\n";
    return 1;
  }
  const uint64_t safe_checksum = Checksum(safe_output);
  const uint64_t fast_checksum = Checksum(fast_output);
  if (safe_checksum != fast_checksum) {
    std::cerr << "checksum mismatch\n";
    return 1;
  }

  std::vector<double> safe_times;
  std::vector<double> fast_times;
  std::vector<double> ratios;
  for (int round = 0; round < 7; ++round) {
    double safe_seconds = 0;
    double fast_seconds = 0;
    if ((round & 1) == 0) {
      auto start = std::chrono::steady_clock::now();
      for (uint32_t i = 0; i < kRepeats; ++i) {
        if (!run_safe()) {
          return 1;
        }
      }
      safe_seconds = SecondsSince(start);
      start = std::chrono::steady_clock::now();
      for (uint32_t i = 0; i < kRepeats; ++i) {
        run_fast();
      }
      fast_seconds = SecondsSince(start);
    } else {
      auto start = std::chrono::steady_clock::now();
      for (uint32_t i = 0; i < kRepeats; ++i) {
        run_fast();
      }
      fast_seconds = SecondsSince(start);
      start = std::chrono::steady_clock::now();
      for (uint32_t i = 0; i < kRepeats; ++i) {
        if (!run_safe()) {
          return 1;
        }
      }
      safe_seconds = SecondsSince(start);
    }
    safe_times.push_back(safe_seconds);
    fast_times.push_back(fast_seconds);
    ratios.push_back(fast_seconds / safe_seconds);
  }

  std::sort(safe_times.begin(), safe_times.end());
  std::sort(fast_times.begin(), fast_times.end());
  std::sort(ratios.begin(), ratios.end());
  const double safe_seconds = safe_times[safe_times.size() / 2];
  const double fast_seconds = fast_times[fast_times.size() / 2];
  const double ratio = ratios[ratios.size() / 2];
  const double pixels = static_cast<double>(kPixelCount) * kRepeats;
  const double safe_mpps = pixels / safe_seconds / 1e6;
  const double fast_mpps = pixels / fast_seconds / 1e6;
  const uint64_t peak_bytes = PeakResidentBytes();

  std::cout << "safe throughput:    " << safe_mpps << " Mpixel/s\n"
            << "raw lookup:         " << fast_mpps << " Mpixel/s\n"
            << "safe/raw ratio:     " << ratio << " (gate >= "
            << kMinimumThroughputRatio << ")\n"
            << "peak RSS:           " << peak_bytes / (1024.0 * 1024.0)
            << " MiB (gate <= "
            << pc::kMemoryBudgetBytes / (1024.0 * 1024.0) << " MiB)\n";

  if (ratio < kMinimumThroughputRatio) {
    std::cerr << "throughput gate failed\n";
    return 1;
  }
  if (peak_bytes > pc::kMemoryBudgetBytes) {
    std::cerr << "memory gate failed\n";
    return 1;
  }
  return 0;
}
