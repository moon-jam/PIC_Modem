#!/usr/bin/env python3
"""Run build/modem.hex on a simulated PIC18F4520 (gpsim) through one whole call,
check what the PC and the line see, and check code size and ISR time budgets."""
import os
import re
import subprocess
import sys
import tempfile

FCY = 10_000_000                    # instruction cycles per second at 40 MHz
SIZE_BUDGET = {"Program": 8192, "Data": 1024}  # V.22 (src/v22.c) needs ~6 KB and ~650 B
ISR_BUDGET = 256                    # cycles, timed in V.21 data mode; TMR2 interrupts every 512
HERE = os.path.dirname(os.path.abspath(__file__))
HEX = os.path.join(HERE, "..", "build", "modem.hex")
LOG_REGS = {0xFAD: "txreg", 0xF8B: "latc", 0xF8C: "latd", 0xFBE: "ccpr1l"}


def cyc(sec):
    return int(sec * FCY)


def uart(events, t, text, baud=9600):
    """PC -> PIC bytes on RC7, 8N1."""
    bit = FCY / baud
    for ch in text.encode():
        for k, b in enumerate([0] + [ch >> i & 1 for i in range(8)] + [1]):
            events.append((cyc(t) + int(k * bit), b))
        t += 10.5 / baud


def tone_plan(plan):
    """[(t, freq or None)] -> square wave edges on RC1, phase continuous."""
    edges, level, t = [], 0, plan[0][0]
    for (start, f), (end, _) in zip(plan, plan[1:]):
        t = max(t, start)
        if f is None:
            if level:
                edges.append((cyc(t), 0))
                level = 0
            t = end
            continue
        while t + 0.5 / f <= end:
            t += 0.5 / f
            level ^= 1
            edges.append((cyc(t), level))
    return edges


def fsk_bytes(t, data, mark=1650, space=1850, baud=300):
    plan = []
    for ch in data.encode():
        for b in [0] + [ch >> i & 1 for i in range(8)] + [1]:
            plan.append((t, mark if b else space))
            t += 1 / baud
    return plan


def stimulus(name, pin, events):
    pts = ",\n".join(f"{c}, {v}" for c, v in sorted(events))
    return (f"stimulus asynchronous_stimulus\ninitial_state {1 if name == 'host_tx' else 0}\n"
            f"start_cycle 0\nperiod 0\n{{ {pts} }}\nname {name}\nend\n"
            f"node n_{name}\nattach n_{name} {name} {pin}\n")


def run_gpsim(script, workdir):
    path = os.path.join(workdir, "sim.stc")
    with open(path, "w") as f:
        f.write(script)
    # gpsim falls back to its prompt on a bad script; the timeout ends that
    r = subprocess.run(["gpsim", "-i", "-c", path], capture_output=True, text=True, timeout=300)
    return r.stdout


def parse_log(path):
    events, cycle = [], 0
    for ln in open(path):
        if ln.startswith("0x"):
            cycle = int(ln.split()[0], 16)
        else:
            m = re.search(r"Wrote: 0x([0-9A-F]+) to \w+\(0x([0-9A-F]+)\)", ln)
            if m and int(m.group(2), 16) in LOG_REGS:
                events.append((cycle, LOG_REGS[int(m.group(2), 16)], int(m.group(1), 16)))
    return events


def bit_edges(events, reg, bit):
    """[(cycle, 0/1)] each time a port bit changes."""
    out, last = [], 0
    for c, r, v in events:
        if r == reg and (v >> bit & 1) != last:
            last = v >> bit & 1
            out.append((c, last))
    return out


def tx_tones(events):
    """PWM duty -> [(cycle, freq)] from half-cycle crossings of the VREF level."""
    duty = [(c, v - 31.75) for c, r, v in events if r == "ccpr1l"]
    cross = []
    for (c0, a), (c1, b) in zip(duty, duty[1:]):
        if (a < 0) != (b < 0):
            cross.append(c0 + (c1 - c0) * a / (a - b))
    return [((x0 + x1) / 2, FCY / (2 * (x1 - x0))) for x0, x1 in zip(cross, cross[1:])]


def decode_fsk(tones, mark, space, baud=300):
    """Software UART over the tone timeline: 8N1, mark = 1."""
    split = (mark + space) / 2
    level = [(c, (f < split) == (mark < split)) for c, f in tones]
    bit, out, i = FCY / baud, [], 0

    def at(c):
        nonlocal i
        while i + 1 < len(level) and level[i + 1][0] <= c:
            i += 1
        return level[i][1]

    k = 1
    while k < len(level):
        if level[k - 1][1] and not level[k][1]:
            start = level[k][0]
            i = k
            bits = [at(start + bit * (n + 0.5)) for n in range(10)]
            if not bits[0] and bits[9]:
                out.append(sum(b << n for n, b in enumerate(bits[1:9])))
            while k < len(level) and level[k][0] < start + bit * 9.5:
                k += 1
        k += 1
    return bytes(out).decode(errors="replace")


def isr_cycles(out):
    """Cycles from the vector (0x0008) to the end of retfie, per interrupt."""
    times, entry, prev = {}, None, 0
    for ln in out.splitlines():
        p = ln.split()
        if len(p) < 4 or p[1] != "p18f4520":
            continue
        c = int(p[0], 16)
        if c - prev > 3:                    # no instruction takes longer: a gap between dumps
            entry = None
        prev = c
        if p[2] == "0x0008":
            entry = c
        elif "retfie" in ln and entry is not None:
            times[entry] = c + 2 - entry    # dumps overlap
            entry = None
    return list(times.values())


def main():
    # Scenario: commands, ATD, answer tone then remote carrier, data both ways,
    # +++ escape, ATO, remote hangs up, ATH.
    host = []
    for t, text in [(0.02, "AT\r"), (0.05, "ATE0\r"), (0.08, "AT\r"), (0.11, "ATX\r"),
                    (0.14, "ATD\r"), (1.30, "ok\r"), (2.40, "+++"), (3.60, "ATO\r"), (4.00, "ATH\r")]:
        uart(host, t, text)
    plan = [(0.0, None), (0.20, 2100), (0.50, 1650)] + fsk_bytes(1.30, "Hi") + \
           [(1.30 + 20 / 300, 1650), (3.80, None), (4.10, None)]
    # ISR events to time: bit tick, RX_CMP capture, TX frame loaded, RX byte stored
    syms = {ln.split()[0]: int(ln.split()[2], 16) for ln in open(os.path.join(HERE, "..", "build", "modem.map"))
            if re.match(r"_(ticks|last_cap|txq_out|rxq_in) ", ln)}
    LOG_REGS.update({a: n for n, a in syms.items()})

    with tempfile.TemporaryDirectory() as tmp:
        log = os.path.join(tmp, "sim.log")
        setup = f"processor p18f4520\nload {os.path.abspath(HEX)}\n"
        setup += stimulus("host_tx", "portc7", host) + stimulus("line_rx", "portc1", tone_plan(plan))
        script = setup + f'log on "{log}"\n' + "".join(f"log w 0x{a:X}\n" for a in LOG_REGS)
        run_gpsim(script + f"break c {cyc(4.10)}\nrun\nlog off\nquit\n", tmp)
        events = parse_log(log) if os.path.exists(log) else []
        # Second run: dump the trace right after each ISR event while "ok" goes
        # out and "Hi" comes in, so every ISR path gets timed.
        marks = sorted({c for c, r, v in events if r.startswith("_") and cyc(1.30) < c < cyc(1.38)})
        out = run_gpsim(setup + "".join(f"break c {c + 300}\nrun\ntrace 2000\n" for c in marks)
                        + "quit\n", tmp)

    pc = "".join(chr(v) for c, r, v in events if r == "txreg")
    first = lambda edges, val, after=0: next((c / FCY for c, v in edges if v == val and c >= cyc(after)), None)
    hook, led_cd = bit_edges(events, "latc", 0), bit_edges(events, "latd", 1)
    led_oh = bit_edges(events, "latd", 0)
    tones = tx_tones(events)
    idle = [f for c, f in tones if cyc(0.8) < c < cyc(1.2)]
    sent = decode_fsk([(c, f) for c, f in tones if c < cyc(3.8)], mark=980, space=1180)
    space = [f for c, f in tones if f > 1080]
    isr = isr_cycles(out)
    cd_on, connect = first(led_cd, 1), pc.find("CONNECT")

    expect_pc = ("AT\r\r\nOK\r\nATE0\r\r\nOK\r\n\r\nOK\r\n\r\nERROR\r\n\r\nCONNECT 300\r\nHi"
                 "\r\nOK\r\n\r\nCONNECT 300\r\n\r\nNO CARRIER\r\n\r\nOK\r\n")
    checks = [
        ("PC sees every reply in order", pc == expect_pc, repr(pc)),
        ("ATD takes the line off-hook", first(hook, 1) and 0.14 < first(hook, 1) < 0.16, first(hook, 1)),
        ("LED_OH follows the hook", len(led_oh) == len(hook) and
         all(abs(a[0] - b[0]) < 10 and a[1] == b[1] for a, b in zip(led_oh, hook)), f"{led_oh} {hook}"),
        ("2100 Hz answer tone is not a carrier", cd_on and cd_on > 0.50, cd_on),
        ("carrier detected within 0.2 s of 1650 Hz", cd_on and cd_on < 0.70, cd_on),
        ("our mark tone is 980 Hz", idle and abs(sum(idle) / len(idle) - 980) < 2,
         idle and round(sum(idle) / len(idle), 1)),
        ("our space tone is 1180 Hz", space and abs(max(space, key=space.count) - 1180) < 40,
         space and round(sum(space) / len(space), 1)),
        ("line carries the typed line on Return, not +++", sent == "ok\r\n", repr(sent)),
        ("remote hangup drops the hook within 50 ms",
         first(hook, 0, 3.8) and first(hook, 0, 3.8) < 3.85, first(hook, 0, 3.8)),
        ("LED_CD off after remote hangup", first(led_cd, 0, 3.8) and first(led_cd, 0, 3.8) < 3.85, first(led_cd, 0, 3.8)),
        (f"ISR worst case <= {ISR_BUDGET} cycles", isr and max(isr) <= ISR_BUDGET,
         isr and f"max {max(isr)}, mean {sum(isr) / len(isr):.0f} over {len(isr)} interrupts"),
    ]
    for line in open(os.path.join(HERE, "..", "build", "build.log")):
        m = re.match(r"\s*(Program|Data) space\s+used\s+\w+h \(\s*(\d+)\)", line)
        if m:
            used = int(m.group(2))
            checks.append((f"{m.group(1)} <= {SIZE_BUDGET[m.group(1)]} bytes",
                           used <= SIZE_BUDGET[m.group(1)], used))

    if isr:
        load = sum(isr) / len(isr) / 512 * 100
        print(f"ISR load while sending and receiving: {load:.0f}% of the CPU")
    failed = 0
    for name, ok, detail in checks:
        failed += not ok
        print(f"{'PASS' if ok else 'FAIL'}  {name}  [{detail}]")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
