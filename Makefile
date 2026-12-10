CXX ?= c++
CPPFLAGS ?= -Iinclude
CXXFLAGS ?= -O3 -DNDEBUG -std=c++17 -Wall -Wextra -Wpedantic
THREAD_FLAGS ?= -pthread

BUILD_DIR := build
LIB_SOURCES := src/palette.cpp src/stream_codec.cpp
COMMON_HEADERS := include/palette_codec.h src/detail.h

.PHONY: all test bench verify asan clean

all: $(BUILD_DIR)/test_codec $(BUILD_DIR)/bench_codec

$(BUILD_DIR):
	mkdir -p $(BUILD_DIR)

$(BUILD_DIR)/test_codec: $(LIB_SOURCES) tests/test_codec.cpp $(COMMON_HEADERS) | $(BUILD_DIR)
	$(CXX) $(CXXFLAGS) $(CPPFLAGS) $(THREAD_FLAGS) $(LIB_SOURCES) tests/test_codec.cpp -o $@

$(BUILD_DIR)/bench_codec: $(LIB_SOURCES) bench/bench_codec.cpp $(COMMON_HEADERS) | $(BUILD_DIR)
	$(CXX) $(CXXFLAGS) $(CPPFLAGS) $(THREAD_FLAGS) $(LIB_SOURCES) bench/bench_codec.cpp -o $@

$(BUILD_DIR)/test_codec_asan: $(LIB_SOURCES) tests/test_codec.cpp $(COMMON_HEADERS) | $(BUILD_DIR)
	$(CXX) -O1 -g -std=c++17 -Wall -Wextra -Wpedantic \
		-fsanitize=address,undefined -fno-omit-frame-pointer \
		$(CPPFLAGS) $(THREAD_FLAGS) $(LIB_SOURCES) tests/test_codec.cpp -o $@

test: $(BUILD_DIR)/test_codec
	./$(BUILD_DIR)/test_codec

bench: $(BUILD_DIR)/bench_codec
	./$(BUILD_DIR)/bench_codec

asan: $(BUILD_DIR)/test_codec_asan
	./$(BUILD_DIR)/test_codec_asan

verify: test bench

clean:
	rm -rf $(BUILD_DIR)
