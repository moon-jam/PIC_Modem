XC8  ?= /Applications/microchip/xc8/v4.00/bin/xc8-cc
DFP  ?= $(HOME)/.mchp_packs/Microchip/PIC18Fxxxx_DFP/1.8.178/xc8
OPT  ?= -Os
PORT ?= $(firstword $(wildcard /dev/cu.wchusbserial* /dev/cu.usbserial*))

SRC := $(wildcard src/*.c)
HEX := build/modem.hex

.PHONY: all flash connect disconnect erase monitor check clean

all: $(HEX)

$(HEX): $(SRC) $(wildcard src/*.h) Makefile
	@mkdir -p build
	cd build && "$(XC8)" -mcpu=18F4520 "-mdfp=$(DFP)" $(OPT) -Wl,-Map=modem.map \
	    $(abspath $(SRC)) -o modem.elf > build.log 2>&1 || { cat build.log; exit 1; }
	@grep -E 'space +used' build/build.log

src/sine.h: tools/gen_sine.py
	python3 $< > $@

flash: $(HEX)
	tools/ipe.sh flash $(HEX)

connect disconnect erase:
	tools/ipe.sh $@

monitor:
	@test -n "$(PORT)" || { echo "No USB serial port. Run: make monitor PORT=/dev/cu.xxx"; exit 1; }
	screen $(PORT) 9600

check: $(HEX)
	python3 tools/check.py

clean:
	rm -rf build
