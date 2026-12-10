CC      ?= gcc
CFLAGS  ?= -O2 -Wall -Wextra -std=c11
LDFLAGS ?= -pthread

SRC     = src/bmtx.c
TEST    = tests/test_bmtx.c
BENCH   = bench/bench_bmtx.c

.PHONY: all test bench clean

all: test_bmtx bench_bmtx

test_bmtx: $(SRC) $(TEST) src/bmtx.h src/crc32.h
	$(CC) $(CFLAGS) -o $@ $(SRC) $(TEST) $(LDFLAGS)

bench_bmtx: $(SRC) $(BENCH) src/bmtx.h src/crc32.h
	$(CC) $(CFLAGS) -o $@ $(SRC) $(BENCH) $(LDFLAGS)

test: test_bmtx
	./test_bmtx

bench: bench_bmtx
	./bench_bmtx

clean:
	rm -f test_bmtx bench_bmtx
