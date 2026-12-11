CC ?= cc
CFLAGS ?= -O3 -std=c11 -Wall -Wextra -Werror
LDLIBS ?= -ldl
GUILLOTINE_INCLUDE ?= ../guillotine/sdks/c/include

build/evmc-benchmark: benchmark.c build/fixtures.inc
	$(CC) $(CFLAGS) -I"$(GUILLOTINE_INCLUDE)" -Ibuild -o $@ benchmark.c $(LDLIBS)

build/fixtures.inc: generate-fixture.py ../fixtures/osaka.json
	mkdir -p build
	python3 generate-fixture.py > $@
