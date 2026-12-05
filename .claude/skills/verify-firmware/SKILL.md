---
name: verify-firmware
description: Verify the PIC18F4520 V.21 modem firmware in firmware/ on a simulated chip (gpsim) and, when a board is attached, on hardware. Use after any change under firmware/, before committing firmware, or when asked whether the modem firmware works, how big it is, or how much CPU the ISR takes.
---

# Verify the modem firmware

The firmware is a V.21 originate modem driven by AT commands over the UART. See `firmware/README.md` for the pin map and command set.

## Launch

```sh
cd firmware
make            # build/modem.hex, prints Program and Data space used
make check      # gpsim run of one whole call plus size and ISR budgets, about 5 s
```

`make check` exits 0 only when every line prints `PASS`.

## Doctor

Run these when anything looks wrong:

```sh
/Applications/microchip/xc8/v4.00/bin/xc8-cc --version | head -1   # XC8 V4.00
which gpsim                                                          # brew install gpsim
grep -iE 'warning|error' firmware/build/build.log                    # expect no output
```

## Drive

`firmware/tools/check.py` writes a gpsim script, runs `build/modem.hex`, and asserts on register writes. The scenario lives at the top of `main()`:

- `host`: bytes the PC sends on RC7, as `(seconds, text)`.
- `plan`: the remote modem's tone on RC1, as `(seconds, Hz or None)`. `fsk_bytes()` adds FSK data at 1650/1850 Hz.
- `checks`: one `(name, ok, detail)` per behavior.

Each new behavior needs one step in the scenario and one entry in `checks`. Derive the expected value from the requirement, not from what the firmware printed. After you add a check, break the firmware once (for example change `STEP(980)`), and confirm that the check fails.

gpsim gotchas:

- Never name a stimulus `pc`. It is the program counter, and gpsim silently drops back to its prompt.
- Relative paths in a script resolve against the script's own directory.
- A script stops at its first execution breakpoint. Only cycle breakpoints (`break c`) chain.

Hardware path, only when a PICkit 3 and the board are attached:

```sh
make connect && make flash && make monitor   # type AT, expect OK
```

Never run `make erase` or `make flash` unless the user asked for it. Both overwrite the chip.

## Evidence

- `make check` output: the PASS and FAIL lines, the ISR max and mean cycles, and the sizes.
- `firmware/build/build.log` and `firmware/build/modem.map`: the memory summary and the symbol addresses.
- To compare optimization levels, run `make clean && make OPT=-O2 check`. The table in `firmware/README.md` holds the last measurement. Update it when the code changes.

## Cleanup

`make clean` removes `build/`. `make disconnect` closes a Boost session you opened. gpsim scratch files live in a temporary directory that `check.py` deletes.
