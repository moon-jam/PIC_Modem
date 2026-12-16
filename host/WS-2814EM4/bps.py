"""Measure the PIC modem's real bit rate against the commercial modem.

Close the GUI and any terminal on both ports first.
"""
import argparse
import statistics
import time
from typing import NamedTuple

import serial


class Mode(NamedTuple):
    handshake: bytes      # commercial modem settings, after "AT"
    to_pic_bps: int
    from_pic_bps: int
    to_pic_chars: int


class Result(NamedTuple):
    to_pic_bps: float
    from_pic_bps: float
    wrong: int


MODES = {
    "v21": Mode(b"N0B0%B300\\N0%C0", 300, 300, 240),
    "v22": Mode(b"N0B0%B1200\\N0%C0", 1200, 1200, 600),
    "v23": Mode(b"N0B2%B1200\\N0%C0", 1200, 75, 600),
}
BITS_PER_CHAR = 10        # 8N1: start, 8 data, stop
PIC_LINE = 60             # the firmware sends at most MSG_MAX = 62 characters per Return
SKIP = 10


def drain(port, secs):
    data, end = b"", time.time() + secs
    while time.time() < end:
        data += port.read(4096)
    return data


def timed(src, dst, data, expect, limit):
    """Send data; return what arrived and the bit rate after the first SKIP characters.

    The commercial modem holds back the first few characters it receives, so
    timing from the first one reads about 5 characters too fast."""
    dst.reset_input_buffer()
    src.write(data)
    start, got, mark = time.time(), b"", None
    while time.time() - start < limit and len(got) < expect:
        d = dst.read(4096)
        if d:
            got += d
            now = time.time()
            if mark is None and len(got) >= SKIP:
                mark = (len(got), now)
            last = (len(got), now)
    if mark is None or last[1] <= mark[1]:
        return got, 0.0
    return got, (last[0] - mark[0]) * BITS_PER_CHAR / (last[1] - mark[1])


def count_wrong(got, ch, n):
    return sum(c != ch for c in got[:n]) + n - min(n, len(got))


def hang_up(port):
    time.sleep(1.2)
    port.write(b"+++")
    time.sleep(1.5)
    port.write(b"ATH\r")
    drain(port, 1.5)


def call(modem, pic, mode, speaker):
    modem.write(b"ATE0\\Q0" + mode.handshake + b"M%d\r" % speaker)
    drain(modem, 1)
    modem.write(b"ATA\r")
    time.sleep(0.3)
    pic.reset_input_buffer()
    pic.write(b"ATD\r")
    reply = drain_until(pic, b"CONNECT", 40)
    if b"CONNECT" not in reply:
        hang_up(modem)
        return None
    drain(pic, 1.5)
    drain(modem, 0.5)

    n = mode.to_pic_chars
    got, to_pic = timed(modem, pic, b"x" * n, n, 30)
    got2, from_pic = timed(pic, modem, b"y" * PIC_LINE + b"\r", PIC_LINE, 30)
    hang_up(pic)
    hang_up(modem)
    return Result(to_pic, from_pic,
                  count_wrong(got, ord("x"), n) + count_wrong(got2, ord("y"), PIC_LINE))


def drain_until(port, token, secs):
    data, end = b"", time.time() + secs
    while time.time() < end and token not in data:
        data += port.read(100)
    return data


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--modes", default="v21,v22,v23")
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument("--speaker", type=int, choices=(0, 1, 2), default=1,
                    help="commercial modem speaker: 0 off, 1 until CONNECT, 2 always")
    ap.add_argument("--pic", default="/dev/cu.usbserial-A5069RR4")
    ap.add_argument("--modem", default="/dev/cu.usbserial-D306PFQF")
    a = ap.parse_args()

    modem = serial.Serial(a.modem, 115200, timeout=0.01)
    pic = serial.Serial(a.pic, 9600, timeout=0.01)
    modem.dtr = modem.rts = pic.dtr = pic.rts = True
    time.sleep(0.5)

    print("mode  direction   nominal  measured (min..max over runs)  wrong chars")
    for name in a.modes.split(","):
        mode = MODES[name]
        runs = [r for r in (call(modem, pic, mode, a.speaker) for _ in range(a.runs)) if r]
        if not runs:
            print(f"{name}   no connection in {a.runs} tries")
            continue
        wrong = sum(r.wrong for r in runs)
        for label, nominal, v in (("to PIC  ", mode.to_pic_bps, [r.to_pic_bps for r in runs]),
                                  ("from PIC", mode.from_pic_bps, [r.from_pic_bps for r in runs])):
            print(f"{name}   {label}  {nominal:6}   {statistics.mean(v):7.1f}  "
                  f"({min(v):.1f}..{max(v):.1f}, {len(v)} runs)")
        print(f"{name}   wrong characters: {wrong}")
    modem.write(b"ATZ\r")
    drain(modem, 2)


if __name__ == "__main__":
    main()
