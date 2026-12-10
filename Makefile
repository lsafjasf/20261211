CC      ?= gcc
CFLAGS  ?= -std=c11 -O2 -Wall -Wextra -pthread
LDFLAGS ?= -pthread

all: stress_test

stress_test: stress_test.o remap_service.o
	$(CC) $(LDFLAGS) -o $@ $^

%.o: %.c remap_service.h
	$(CC) $(CFLAGS) -c -o $@ $<

test: stress_test
	./stress_test

clean:
	rm -f stress_test *.o

.PHONY: all test clean
