BUILD ?= build
CMAKE ?= cmake

.PHONY: all test bench clean

all:
	$(CMAKE) -S . -B $(BUILD) -DCMAKE_BUILD_TYPE=Release
	$(CMAKE) --build $(BUILD) -j

test: all
	ctest --test-dir $(BUILD) --output-on-failure

bench: all
	./$(BUILD)/blockcodec_bench

clean:
	rm -rf $(BUILD)

