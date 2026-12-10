#include "blockcodec/container.hpp"
#include "blockcodec/decoder.hpp"

#include <charconv>
#include <fstream>
#include <iostream>
#include <limits>
#include <memory>
#include <string>
#include <string_view>

namespace {

struct Arguments {
    std::string input;
    std::string output;
    blockcodec::ContainerOptions container;
    blockcodec::DecodeOptions decoder;
    bool validate_only = false;
    bool show_help = false;
};

void print_usage(std::ostream& stream) {
    stream <<
        "Usage: blockdec [options] INPUT [OUTPUT]\n"
        "\n"
        "Decode or validate a BLK1 stream of raw LZ4 blocks. Use '-' for\n"
        "standard input/output. Rejected blocks are transactional and never\n"
        "enter the history used by later blocks.\n"
        "\n"
        "Options:\n"
        "  --validate            Validate only; do not write decoded bytes\n"
        "  --stop-on-error       Stop at the first rejected block\n"
        "  --block-local         Disable cross-block references (baseline)\n"
        "  --window N            History window in bytes (<= 65536)\n"
        "  --max-block-input N   Maximum compressed block size\n"
        "  --max-block-output N  Maximum decoded block size\n"
        "  -h, --help            Show this help\n"
        "\n"
        "N accepts optional K, M, KiB, or MiB suffixes.\n";
}

bool parse_size(std::string_view text, std::size_t& value) {
    std::uint64_t multiplier = 1;
    if (text.ends_with("KiB")) {
        multiplier = 1024;
        text.remove_suffix(3);
    } else if (text.ends_with("MiB")) {
        multiplier = 1024 * 1024;
        text.remove_suffix(3);
    } else if (text.ends_with("K") || text.ends_with("k")) {
        multiplier = 1024;
        text.remove_suffix(1);
    } else if (text.ends_with("M") || text.ends_with("m")) {
        multiplier = 1024 * 1024;
        text.remove_suffix(1);
    }
    if (text.empty()) {
        return false;
    }
    std::uint64_t parsed = 0;
    const auto result =
        std::from_chars(text.data(), text.data() + text.size(), parsed);
    if (result.ec != std::errc{} ||
        result.ptr != text.data() + text.size() ||
        parsed > std::numeric_limits<std::size_t>::max() / multiplier) {
        return false;
    }
    value = static_cast<std::size_t>(parsed * multiplier);
    return value != 0;
}

bool parse_arguments(int argc, char** argv, Arguments& arguments,
                     std::string& error) {
    bool has_input = false;
    for (int index = 1; index < argc; ++index) {
        const std::string_view argument = argv[index];
        if (argument == "-h" || argument == "--help") {
            arguments.show_help = true;
            return true;
        }
        if (argument == "--validate") {
            arguments.validate_only = true;
        } else if (argument == "--stop-on-error") {
            arguments.container.continue_after_bad_block = false;
        } else if (argument == "--block-local") {
            arguments.decoder.mode = blockcodec::ValidationMode::BlockLocal;
        } else if (argument == "--window" ||
                   argument == "--max-block-input" ||
                   argument == "--max-block-output") {
            if (++index == argc) {
                error = "missing value for " + std::string(argument);
                return false;
            }
            std::size_t value = 0;
            if (!parse_size(argv[index], value)) {
                error = "invalid size for " + std::string(argument);
                return false;
            }
            if (argument == "--window") {
                arguments.decoder.window_size = value;
            } else if (argument == "--max-block-input") {
                arguments.decoder.max_block_input = value;
            } else {
                arguments.decoder.max_block_output = value;
            }
        } else if (argument.starts_with('-') && argument != "-") {
            error = "unknown option: " + std::string(argument);
            return false;
        } else if (!has_input) {
            arguments.input = argument;
            has_input = true;
        } else if (arguments.output.empty()) {
            arguments.output = argument;
        } else {
            error = "too many positional arguments";
            return false;
        }
    }
    if (!has_input) {
        error = "missing INPUT";
        return false;
    }
    if (arguments.validate_only && !arguments.output.empty()) {
        error = "--validate does not accept an OUTPUT path";
        return false;
    }
    return true;
}

bool open_input(const std::string& path, std::ifstream& file,
                std::istream*& stream) {
    if (path == "-") {
        stream = &std::cin;
        return true;
    }
    file.open(path, std::ios::binary);
    if (!file) {
        return false;
    }
    stream = &file;
    return true;
}

bool open_output(const std::string& path, std::ofstream& file,
                 std::ostream*& stream) {
    if (path.empty() || path == "-") {
        stream = &std::cout;
        return true;
    }
    file.open(path, std::ios::binary | std::ios::trunc);
    if (!file) {
        return false;
    }
    stream = &file;
    return true;
}

}  // namespace

int main(int argc, char** argv) {
    Arguments arguments;
    std::string argument_error;
    if (!parse_arguments(argc, argv, arguments, argument_error)) {
        std::cerr << "blockdec: " << argument_error << "\n\n";
        print_usage(std::cerr);
        return 1;
    }
    if (arguments.show_help) {
        print_usage(std::cout);
        return 0;
    }

    std::ifstream input_file;
    std::istream* input = nullptr;
    if (!open_input(arguments.input, input_file, input)) {
        std::cerr << "blockdec: cannot open input: " << arguments.input
                  << "\n";
        return 1;
    }

    std::ofstream output_file;
    std::ostream* output = nullptr;
    if (!arguments.validate_only &&
        !open_output(arguments.output, output_file, output)) {
        std::cerr << "blockdec: cannot open output: " << arguments.output
                  << "\n";
        return 1;
    }

    blockcodec::Decoder decoder(arguments.decoder);
    const auto report = blockcodec::decode_container(
        *input, output, decoder, arguments.container);

    std::cerr << "frames=" << report.frames
              << " accepted=" << report.accepted
              << " rejected=" << report.rejected
              << " bytes_in=" << report.bytes_read
              << " bytes_out=" << report.bytes_written
              << " mode="
              << (arguments.decoder.mode ==
                          blockcodec::ValidationMode::CrossBlock
                      ? "cross-block"
                      : "block-local");
    if (report.error != blockcodec::ContainerError::None) {
        std::cerr << " error="
                  << blockcodec::container_error_name(report.error);
    }
    if (report.last_decode_error != blockcodec::DecodeError::None) {
        std::cerr << " last_block_error="
                  << blockcodec::error_name(report.last_decode_error);
    }
    std::cerr << "\n";

    if (report.error != blockcodec::ContainerError::None) {
        return 3;
    }
    return report.rejected == 0 ? 0 : 2;
}
