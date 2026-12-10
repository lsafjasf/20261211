CXX ?= g++
CPPFLAGS ?= -Iinclude
CXXFLAGS ?= -O2 -g -std=c++17 -Wall -Wextra -Wpedantic -Wconversion -Wshadow
LDFLAGS ?=

CORE_SOURCES := src/dictionary.cpp src/snapshot.cpp
CORE_OBJECTS := $(CORE_SOURCES:src/%.cpp=build/%.o)
TARGETS := build/dictdb build/dictionary_tests build/dictionary_bench

.PHONY: all test bench clean

all: $(TARGETS)

build:
	mkdir -p build

build/%.o: src/%.cpp | build
	$(CXX) $(CPPFLAGS) $(CXXFLAGS) -c $< -o $@

build/dictdb: $(CORE_OBJECTS) build/main.o
	$(CXX) $(CXXFLAGS) $^ $(LDFLAGS) -o $@

build/dictionary_tests: $(CORE_OBJECTS) build/test_dictionary.o
	$(CXX) $(CXXFLAGS) $^ $(LDFLAGS) -o $@

build/dictionary_bench: $(CORE_OBJECTS) build/benchmark.o
	$(CXX) $(CXXFLAGS) $^ $(LDFLAGS) -o $@

build/main.o: src/main.cpp | build
	$(CXX) $(CPPFLAGS) $(CXXFLAGS) -c $< -o $@

build/test_dictionary.o: tests/test_dictionary.cpp | build
	$(CXX) $(CPPFLAGS) $(CXXFLAGS) -c $< -o $@

build/benchmark.o: bench/benchmark.cpp | build
	$(CXX) $(CPPFLAGS) $(CXXFLAGS) -c $< -o $@

test: build/dictionary_tests
	./build/dictionary_tests

bench: build/dictionary_bench
	./build/dictionary_bench

clean:
	rm -rf build
