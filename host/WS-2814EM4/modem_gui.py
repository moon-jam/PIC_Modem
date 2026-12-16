"""
Dial-up Modem GUI - terminal and control panel for analog (RJ11 / PSTN)
Hayes AT-command modems.
"""

import datetime
import json
import os
import queue
import re
import threading
import time
from concurrent.futures import ThreadPoolExecutor

import tkinter as tk
from tkinter import ttk, messagebox, filedialog, scrolledtext

import serial
from serial.tools import list_ports

import dtmf_music as dm

APP_TITLE = "Dial-up Modem GUI"
DEFAULT_PORT = "COM4"   # pre-selected if present
CUSTOM_FILE =os.path.join(os.path.dirname(os.path.abspath(__file__)), "at_commands.json")

ERROR_PREFIXES = ("ERROR", "NO CARRIER", "BUSY", "NO ANSWER", "NO DIALTONE",
                  "NO DIAL TONE", "DELAYED", "BLACKLISTED", "FCERROR")
CALL_END = ("NO CARRIER", "BUSY", "NO ANSWER", "NO DIALTONE", "NO DIAL TONE",
            "DELAYED", "BLACKLISTED")
EOL_OPTIONS = {"CR (\\r)": "\r", "CRLF (\\r\\n)": "\r\n"}
BAUD_RATES = ["2400", "9600", "19200", "38400", "57600", "115200", "230400"]

# Commands that take longer than usual to finish.
LONG_TIMEOUTS = {"ATD": 90, "ATA": 90, "ATO": 15, "ATZ": 10, "AT&F": 10, "ATI": 10, "AT&V": 10}

S_REGISTERS = [
    (0, "Rings before auto-answer (0 = off)"), (1, "Ring counter"),
    (2, "Escape character (43 = '+')"), (3, "Carriage return char"),
    (4, "Line feed char"), (5, "Backspace char"),
    (6, "Wait before blind dialing (s)"), (7, "Wait for carrier after dial (s)"),
    (8, "Pause time for ',' in dial string (s)"), (9, "Carrier detect time (0.1 s)"),
    (10, "Carrier loss to hang-up delay (0.1 s)"), (11, "DTMF tone duration (ms)"),
    (12, "Escape guard time (1/50 s)"),
]

QUICK_COMMANDS = [
    ("General", ["AT", "ATZ", "AT&F", "AT&W", "ATE0", "ATE1", "ATV1", "ATQ0"]),
    ("Information", ["ATI0", "ATI1", "ATI2", "ATI3", "ATI4", "ATI5", "ATI6", "ATI7",
                     "AT&V", "AT+GMI", "AT+GMM", "AT+GMR"]),
    ("Call control", ["ATA", "ATH0", "ATO", "ATS0=0", "ATS0=2", "ATX4", "ATX3", "AT&D2"]),
    ("Speaker", ["ATM0", "ATM1", "ATM2", "ATL0", "ATL1", "ATL2", "ATL3"]),
    ("Fax / voice / country", ["AT+FCLASS=?", "AT+FCLASS?", "AT+FCLASS=0",
                               "AT+GCI?", "AT+GCI=?", "AT+VCID=1"]),
]

CALLER_ID_CMDS = {"AT+VCID=1 (most modems)": "AT+VCID=1",
                  "AT#CID=1 (Rockwell / USR)": "AT#CID=1",
                  "AT%CCID=1 (Lucent / Agere)": "AT%CCID=1",
                  "AT+VCID=2 (raw)": "AT+VCID=2"}
SPEAKER_MODES = {"Off (M0)": "M0", "On until connect (M1)": "M1",
                 "Always on (M2)": "M2", "Off while dialing (M3)": "M3"}
SPEAKER_VOLUMES = {"Very low (L0)": "L0", "Low (L1)": "L1", "Medium (L2)": "L2", "High (L3)": "L3"}

# Handshake settings for Rockwell-style modems (WS-2814EM4): %B = line speed,
# N0/N1 = fixed / auto-negotiate, B0/B1 = ITU / Bell at 1200 and 300 bps,
# B2 with %B1200 = V.23 (the answerer sends 1200 bps, the caller 75),
# \N = error correction, %C = data compression.
# (label, %B speed, B setting)
HS_SPEEDS = [
    ("28800  V.34", "28800", "B0"), ("26400  V.34", "26400", "B0"),
    ("24000  V.34", "24000", "B0"), ("21600  V.34", "21600", "B0"),
    ("19200  V.34", "19200", "B0"), ("16800  V.34", "16800", "B0"),
    ("14400  V.32bis", "14400", "B0"), ("12000  V.32bis", "12000", "B0"),
    ("9600  V.32 / V.32bis", "9600", "B0"), ("7200  V.32bis", "7200", "B0"),
    ("4800  V.32", "4800", "B0"), ("2400  V.22bis", "2400", "B0"),
    ("1200  V.22 (ITU)", "1200", "B0"), ("1200  Bell 212A", "1200", "B1"),
    ("1200/75  V.23", "1200", "B2"),
    ("300  V.21 (ITU)", "300", "B0"), ("300  Bell 103", "300", "B1"),
]
HS_EC = {"V.42 / MNP 自動協商 (\\N3，預設)": "\\N3", "無錯誤校正 (\\N0)": "\\N0",
         "只用 V.42 LAPM (\\N4)": "\\N4", "只用 MNP (\\N2)": "\\N2"}
HS_COMP = {"開 V.42bis / MNP5 (%C1)": "%C1", "關 (%C0)": "%C0"}
# (button label, speed label, fixed speed?, EC label, compression label); None = ATZ
HS_PRESETS = [
    ("1. 2400 最穩定", "2400  V.22bis", True, "無錯誤校正 (\\N0)", "關 (%C0)"),
    ("2. 9600", "9600  V.32 / V.32bis", True, "無錯誤校正 (\\N0)", "關 (%C0)"),
    ("3. 14400 + 校正壓縮", "14400  V.32bis", True,
     "V.42 / MNP 自動協商 (\\N3，預設)", "開 V.42bis / MNP5 (%C1)"),
    ("4. 恢復預設 (ATZ)", None, None, None, None),
]


def build_handshake_cmd(speed_label, fixed, ec_label, comp_label):
    _, speed, bell = next(s for s in HS_SPEEDS if s[0] == speed_label)
    return f"AT{'N0' if fixed else 'N1'}{bell}%B{speed}{HS_EC[ec_label]}{HS_COMP[comp_label]}"


def parse_active_profile(lines):
    """Pick the handshake-related settings out of AT&V's ACTIVE PROFILE block."""
    try:
        start = lines.index("ACTIVE PROFILE:") + 1
    except ValueError:
        return {}
    tokens = " ".join(lines[start:start + 2]).split()
    found = {}
    for t in tokens:
        for key, pat in (("N", r"N\d"), ("B", r"B\d"), ("%B", r"%B\d+"),
                         ("\\N", r"\\N\d"), ("%C", r"%C\d"),
                         ("M", r"M\d"), ("L", r"L\d"), ("X", r"X\d")):
            if re.fullmatch(pat, t):
                found[key] = t
    return found


def default_timeout(cmd):
    up = cmd.upper()
    for prefix, t in LONG_TIMEOUTS.items():
        if up.startswith(prefix):
            return t
    return 5


# ---------------------------------------------------------------------------
# Serial / AT protocol layer
# ---------------------------------------------------------------------------
class Modem:
    """Owns the serial port, a reader thread and request/response matching.

    on_event(kind, text) is called from the reader thread.
    kind: tx, rx, echo, data, info, err, disconnected.
    """

    def __init__(self, on_event):
        self.on_event = on_event
        self.ser = None
        self.eol = "\r"
        self.data_mode = False   # True after CONNECT until NO CARRIER / +++ escape
        self._reader = None
        self._stop = threading.Event()
        self._lock = threading.Lock()
        self._pending = None
        self._done = threading.Event()

    @property
    def is_open(self):
        return self.ser is not None and self.ser.is_open

    def open(self, port, baud, rtscts=False):
        self.ser = serial.Serial(port, baud, timeout=0.1, rtscts=rtscts, write_timeout=2)
        self.ser.dtr = True
        self.data_mode = False
        self._stop.clear()
        self._reader = threading.Thread(target=self._read_loop, daemon=True)
        self._reader.start()

    def close(self):
        self._stop.set()
        if self._reader and self._reader is not threading.current_thread():
            self._reader.join(timeout=1)
        if self.ser:
            try:
                self.ser.close()
            except Exception:
                pass
        self.ser = None
        self.data_mode = False
        self._done.set()  # release any waiting transaction

    def busy_cmd(self):
        """The command currently waiting for a response, or None."""
        p = self._pending
        return p["cmd"] if p else None

    # -- reader thread -----------------------------------------------------
    def _read_loop(self):
        buf, last_cr = b"", False
        while not self._stop.is_set():
            try:
                data = self.ser.read(self.ser.in_waiting or 1)
            except Exception as e:  # device unplugged, etc.
                if not self._stop.is_set():
                    self.on_event("err", f"Serial error: {e}")
                    self.on_event("disconnected", "")
                return
            if not data:
                # In data mode, show partial lines (e.g. a remote "login: " prompt)
                if self.data_mode and buf:
                    self._handle_line(buf.decode("latin-1"), end="")
                    buf, last_cr = b"", False
                continue
            buf += data
            while True:
                m = re.search(rb"[\r\n]", buf)
                if not m:
                    break
                line, sep, buf = buf[:m.start()], m.group(), buf[m.end():]
                crlf = last_cr and sep == b"\n" and not line  # LF of a CRLF pair
                last_cr = sep == b"\r"
                if line.strip() or (self.data_mode and not crlf):
                    self._handle_line(line.decode("latin-1"))

    def _handle_line(self, raw, end="\n"):
        text = raw.strip()
        kind = "data" if self.data_mode else "rx"
        if text.startswith("CONNECT"):
            self.data_mode, kind = True, "rx"
        elif text.startswith(CALL_END):
            self.data_mode, kind = False, "rx"

        pend = self._pending
        if pend is not None:
            if not pend["echo_seen"] and text == pend["cmd"].strip():
                pend["echo_seen"] = True
                kind = "echo"
            else:
                pend["lines"].append(text)
                if self._is_final(text):
                    pend["final"] = text
                    self._done.set()
            if pend["quiet"]:
                return
        self.on_event(kind, raw + end if kind == "data" else text)

    @staticmethod
    def _is_final(text):
        return text == "OK" or text.startswith("CONNECT") or text.startswith(ERROR_PREFIXES)

    # -- transactions (call from worker threads, never the GUI thread) ---------
    def command(self, cmd, timeout=None, raw=None, show=None, log=True):
        """Send cmd (+EOL, or raw bytes) and wait for a final result code.

        Returns (lines, final): lines excludes the echo but includes the
        final line; final is None on timeout. log=False keeps the command
        and its response out of the terminal log.
        """
        if timeout is None:
            timeout = default_timeout(cmd)
        with self._lock:
            if not self.is_open:
                raise RuntimeError("Not connected")
            pend = {"cmd": cmd, "lines": [], "final": None, "echo_seen": raw is not None,
                    "quiet": not log}
            self._done.clear()
            self._pending = pend
            try:
                if log:
                    self.on_event("tx", show if show is not None else cmd)
                self.ser.write(raw if raw is not None else (cmd + self.eol).encode("latin-1", "replace"))
                self._done.wait(timeout)
            finally:
                self._pending = None
            if pend["final"] is None and self.is_open:
                self.on_event("info", f"(no final response to '{show or cmd}' within {timeout}s)")
            return pend["lines"], pend["final"]

    def query(self, cmd, timeout=None):
        """Return response lines (without the final OK) or None on error."""
        lines, final = self.command(cmd, timeout)
        if final != "OK":
            return None
        return [l for l in lines if l != "OK"]

    def write_raw(self, data, label):
        if not self.is_open:
            raise RuntimeError("Not connected")
        self.on_event("tx", label)
        self.ser.write(data)

    def escape(self):
        """'+++' with guard time: return to command mode while staying on line."""
        time.sleep(1.2)  # guard time before
        _, final = self.command("+++", timeout=4, raw=b"+++", show="+++ (escape)")
        if final == "OK":
            self.data_mode = False
            return True
        return False

    def drop_dtr(self):
        """Hang up by dropping DTR (works when the modem is set to AT&D2)."""
        if not self.is_open:
            raise RuntimeError("Not connected")
        self.on_event("tx", "<DTR drop>")
        self.ser.dtr = False
        time.sleep(0.8)
        self.ser.dtr = True
        self.data_mode = False

    def hangup(self):
        """Hang up from any state (called on the worker thread)."""
        if self.data_mode and not self.escape():
            self.on_event("info", "Escape failed - dropping DTR instead.")
            self.drop_dtr()
            time.sleep(0.5)
        self.command("ATH0")


# ---------------------------------------------------------------------------
# GUI
# ---------------------------------------------------------------------------
class ModemGUI:
    MAX_LOG_LINES = 5000

    def __init__(self, root):
        self.root = root
        root.title(APP_TITLE)
        root.geometry("1200x740")
        root.minsize(940, 580)

        self.events = queue.Queue()
        self.modem = Modem(lambda k, t: self.events.put((k, t)))
        self.worker = ThreadPoolExecutor(max_workers=1)
        self.history, self.hist_pos = [], 0
        self.custom_cmds = self._load_custom()
        self.call_started = None
        self.connect_info = ""
        self.ring_count, self.last_ring = 0, 0.0
        self.caller = {}

        self._build_toolbar()
        paned = ttk.PanedWindow(root, orient=tk.HORIZONTAL)
        paned.pack(fill=tk.BOTH, expand=True, padx=6, pady=(0, 6))
        left = ttk.Notebook(paned)
        right = ttk.Frame(paned)
        paned.add(left, weight=2)
        paned.add(right, weight=3)

        self._build_call_tab(left)
        self._build_handshake_tab(left)
        self._build_dtmf_tab(left)
        self._build_quick_tab(left)
        self._build_info_tab(left)
        self._build_sreg_tab(left)
        self._build_terminal(right)

        self._set_connected(False)
        self.refresh_ports()
        root.protocol("WM_DELETE_WINDOW", self.on_close)
        root.after(50, self._drain_events)
        root.after(1000, self._clock_tick)

    # ---------------------------------------------------------------- toolbar
    def _build_toolbar(self):
        bar = ttk.Frame(self.root, padding=6)
        bar.pack(fill=tk.X)

        ttk.Label(bar, text="Port:").pack(side=tk.LEFT)
        self.port_var = tk.StringVar()
        self.port_cb = ttk.Combobox(bar, textvariable=self.port_var, width=36)
        self.port_cb.pack(side=tk.LEFT, padx=2)
        ttk.Button(bar, text="⟳", width=3, command=self.refresh_ports).pack(side=tk.LEFT)

        ttk.Label(bar, text="Baud:").pack(side=tk.LEFT, padx=(10, 2))
        self.baud_var = tk.StringVar(value="115200")
        ttk.Combobox(bar, textvariable=self.baud_var, values=BAUD_RATES, width=8).pack(side=tk.LEFT)

        ttk.Label(bar, text="Line end:").pack(side=tk.LEFT, padx=(10, 2))
        self.eol_var = tk.StringVar(value="CR (\\r)")
        eol_cb = ttk.Combobox(bar, textvariable=self.eol_var, values=list(EOL_OPTIONS),
                              width=11, state="readonly")
        eol_cb.pack(side=tk.LEFT)
        eol_cb.bind("<<ComboboxSelected>>",
                    lambda e: setattr(self.modem, "eol", EOL_OPTIONS[self.eol_var.get()]))

        self.rtscts_var = tk.BooleanVar(value=True)  # full RS-232 cable: hardware flow control
        ttk.Checkbutton(bar, text="RTS/CTS", variable=self.rtscts_var).pack(side=tk.LEFT, padx=10)
        # TX/RX/GND-only cable: the modem never sees RTS, so its default hardware
        # flow control (\Q3) blocks all data in online mode. Send AT\Q0 to fix.
        self.threewire_var = tk.BooleanVar(value=False)
        ttk.Checkbutton(bar, text="3-wire cable (AT\\Q0)",
                        variable=self.threewire_var).pack(side=tk.LEFT)

        self.connect_btn = ttk.Button(bar, text="Open port", command=self.toggle_connect)
        self.connect_btn.pack(side=tk.LEFT, padx=4)
        self.conn_label = ttk.Label(bar, text="● Port closed", foreground="#c0392b")
        self.conn_label.pack(side=tk.LEFT, padx=8)

    # ------------------------------------------------------------- call tab
    def _build_call_tab(self, nb):
        tab = ttk.Frame(nb, padding=8)
        nb.add(tab, text="Phone line")

        # --- line state
        st = ttk.LabelFrame(tab, text="Line state", padding=6)
        st.pack(fill=tk.X)
        self.line_state = tk.StringVar(value="Idle (on hook)")
        self.line_detail = tk.StringVar(value="")
        ttk.Label(st, textvariable=self.line_state, font=("Segoe UI", 13, "bold")).pack(anchor="w")
        ttk.Label(st, textvariable=self.line_detail).pack(anchor="w")

        # --- dialing
        lf = ttk.LabelFrame(tab, text="Dial", padding=6)
        lf.pack(fill=tk.X, pady=(8, 0))
        ttk.Label(lf, text="Number:").grid(row=0, column=0, sticky="w")
        self.dial_number = ttk.Entry(lf, width=26, font=("Consolas", 11))
        self.dial_number.grid(row=0, column=1, columnspan=3, sticky="w", padx=4)
        self.dial_number.bind("<Return>", lambda e: self.dial())

        self.dial_method = tk.StringVar(value="T")
        ttk.Radiobutton(lf, text="Tone", variable=self.dial_method, value="T") \
            .grid(row=1, column=1, sticky="w")
        ttk.Radiobutton(lf, text="Pulse", variable=self.dial_method, value="P") \
            .grid(row=1, column=2, sticky="w")
        self.wait_tone = tk.BooleanVar(value=True)
        ttk.Checkbutton(lf, text="Wait for dial tone (X4; off = blind dial X3)",
                        variable=self.wait_tone).grid(row=2, column=1, columnspan=3, sticky="w")
        self.voice_dial = tk.BooleanVar(value=False)
        ttk.Checkbutton(lf, text="Voice call - just dial, no data connection (adds ';')",
                        variable=self.voice_dial).grid(row=3, column=1, columnspan=3, sticky="w")
        ttk.Label(lf, text="Tip: ',' = pause, 'W' = wait for 2nd dial tone, e.g. 9,5551234",
                  foreground="#666").grid(row=4, column=0, columnspan=4, sticky="w", pady=(4, 0))

        btns = ttk.Frame(lf)
        btns.grid(row=5, column=0, columnspan=4, sticky="w", pady=(8, 0))
        ttk.Button(btns, text="📞 Dial", command=self.dial).pack(side=tk.LEFT)
        ttk.Button(btns, text="Answer", command=self.answer).pack(side=tk.LEFT, padx=4)
        ttk.Button(btns, text="Hang up", command=self.hangup).pack(side=tk.LEFT)
        ttk.Button(btns, text="Escape (+++)", command=self.escape).pack(side=tk.LEFT, padx=4)
        ttk.Button(btns, text="Back online (ATO)",
                   command=lambda: self.send_command("ATO")).pack(side=tk.LEFT)
        ttk.Button(btns, text="Drop DTR", command=self.drop_dtr).pack(side=tk.LEFT, padx=4)

        # --- settings
        sf = ttk.LabelFrame(tab, text="Settings", padding=6)
        sf.pack(fill=tk.X, pady=(8, 0))
        ttk.Label(sf, text="Auto-answer after").grid(row=0, column=0, sticky="w")
        self.aa_rings = tk.StringVar(value="0")
        ttk.Spinbox(sf, from_=0, to=9, width=4, textvariable=self.aa_rings) \
            .grid(row=0, column=1, sticky="w", padx=4)
        ttk.Label(sf, text="rings (0 = off)").grid(row=0, column=2, sticky="w")
        ttk.Button(sf, text="Set", command=self.set_auto_answer).grid(row=0, column=3, padx=4)

        ttk.Label(sf, text="Speaker:").grid(row=1, column=0, sticky="w", pady=4)
        self.spk_mode = tk.StringVar(value="On until connect (M1)")
        ttk.Combobox(sf, textvariable=self.spk_mode, values=list(SPEAKER_MODES),
                     state="readonly", width=22).grid(row=1, column=1, columnspan=2, sticky="w", padx=4)
        self.spk_vol = tk.StringVar(value="Medium (L2)")
        ttk.Combobox(sf, textvariable=self.spk_vol, values=list(SPEAKER_VOLUMES),
                     state="readonly", width=14).grid(row=1, column=3, sticky="w")
        ttk.Button(sf, text="Set", command=self.set_speaker).grid(row=1, column=4, padx=4)

        ttk.Label(sf, text="Caller ID:").grid(row=2, column=0, sticky="w")
        self.cid_cmd = tk.StringVar(value=list(CALLER_ID_CMDS)[0])
        ttk.Combobox(sf, textvariable=self.cid_cmd, values=list(CALLER_ID_CMDS),
                     state="readonly", width=26).grid(row=2, column=1, columnspan=3, sticky="w", padx=4)
        ttk.Button(sf, text="Enable", command=lambda: self.send_command(
            CALLER_ID_CMDS[self.cid_cmd.get()])).grid(row=2, column=4, padx=4)

        # --- incoming call log
        cl = ttk.LabelFrame(tab, text="Incoming calls (caller ID)", padding=6)
        cl.pack(fill=tk.BOTH, expand=True, pady=(8, 0))
        cols = ("time", "number", "name")
        self.call_log = ttk.Treeview(cl, columns=cols, show="headings", height=4)
        for c, w in zip(cols, (140, 140, 160)):
            self.call_log.heading(c, text=c.capitalize())
            self.call_log.column(c, width=w)
        self.call_log.pack(fill=tk.BOTH, expand=True)

    def dial(self):
        num = self.dial_number.get().strip().replace(" ", "").replace("-", "")
        if not num or not self._require_connection():
            return
        if not re.fullmatch(r"[0-9*#,WwPpTt!@+]+", num):
            messagebox.showwarning(APP_TITLE, "The number contains invalid characters.")
            return
        x = "X4" if self.wait_tone.get() else "X3"
        suffix = ";" if self.voice_dial.get() else ""
        self.line_state.set(f"Dialing {num}...")
        self.line_detail.set("")
        self.send_command(f"AT{x}D{self.dial_method.get()}{num}{suffix}")

    def answer(self):
        if self._require_connection():
            self.line_state.set("Answering...")
            self.send_command("ATA")

    def hangup(self):
        if not self._require_connection():
            return
        busy = (self.modem.busy_cmd() or "").upper()
        if re.match(r"AT(X\d)?D|ATA", busy):
            # Any character aborts dialing/answering; the modem then says NO CARRIER.
            self.modem.write_raw(b"\r", "<abort>")
        self.run_bg(self.modem.hangup, then=lambda r: self._set_idle("Hung up"))

    def escape(self):
        if self._require_connection():
            def done(ok):
                if ok is True:
                    self.line_state.set("Connected - command mode")
                    self.line_detail.set("Use 'Back online (ATO)' to resume, 'Hang up' to end.")
            self.run_bg(self.modem.escape, then=done)

    def drop_dtr(self):
        if self._require_connection():
            self.run_bg(self.modem.drop_dtr)

    def set_auto_answer(self):
        try:
            n = int(self.aa_rings.get())
        except ValueError:
            return
        self.send_command(f"ATS0={max(0, min(n, 255))}")

    def set_speaker(self):
        self.send_command(f"AT{SPEAKER_MODES[self.spk_mode.get()]}{SPEAKER_VOLUMES[self.spk_vol.get()]}")

    def _set_idle(self, why=""):
        self.call_started = None
        self.line_state.set("Idle (on hook)")
        if why:
            self.line_detail.set(why)

    def _clock_tick(self):
        if self.call_started is not None:
            secs = int(time.time() - self.call_started)
            self.line_detail.set(self.connect_info + f"   duration {secs // 60:02d}:{secs % 60:02d}")
        if self.ring_count and time.time() - self.last_ring > 8:
            self.ring_count = 0
            if self.line_state.get().startswith("Ringing"):
                self._set_idle("Caller hung up")
        self.root.after(1000, self._clock_tick)

    # -------------------------------------------------------- handshake tab
    def _build_handshake_tab(self, nb):
        tab = ttk.Frame(nb, padding=8)
        nb.add(tab, text="握手設定")

        cur = ttk.LabelFrame(tab, text="目前生效的設定 (AT&V)", padding=6)
        cur.pack(fill=tk.X)
        self.hs_current = tk.StringVar(value="尚未讀取")
        ttk.Label(cur, textvariable=self.hs_current, wraplength=420, justify="left") \
            .pack(side=tk.LEFT, fill=tk.X, expand=True)
        ttk.Button(cur, text="讀取", command=self.read_handshake).pack(side=tk.RIGHT)

        pf = ttk.LabelFrame(tab, text="快速設定（對接測試建議從 1 開始，兩邊設定要一樣）", padding=6)
        pf.pack(fill=tk.X, pady=(8, 0))
        for i, p in enumerate(HS_PRESETS):
            ttk.Button(pf, text=p[0], command=lambda p=p: self._apply_preset(p)) \
                .grid(row=i // 2, column=i % 2, sticky="ew", padx=2, pady=2)
        pf.columnconfigure((0, 1), weight=1)

        cf = ttk.LabelFrame(tab, text="自訂", padding=6)
        cf.pack(fill=tk.X, pady=(8, 0))
        ttk.Label(cf, text="速度 / 調變:").grid(row=0, column=0, sticky="w")
        self.hs_speed = tk.StringVar(value=HS_SPEEDS[0][0])
        ttk.Combobox(cf, textvariable=self.hs_speed, values=[s[0] for s in HS_SPEEDS],
                     state="readonly", width=26).grid(row=0, column=1, sticky="w", padx=4, pady=2)

        ttk.Label(cf, text="速度協商:").grid(row=1, column=0, sticky="w")
        self.hs_fixed = tk.BooleanVar(value=False)
        nf = ttk.Frame(cf)
        nf.grid(row=1, column=1, sticky="w", padx=4, pady=2)
        ttk.Radiobutton(nf, text="自動往下協商 (N1)", variable=self.hs_fixed, value=False) \
            .pack(side=tk.LEFT)
        ttk.Radiobutton(nf, text="固定此速度 (N0)", variable=self.hs_fixed, value=True) \
            .pack(side=tk.LEFT, padx=8)

        ttk.Label(cf, text="錯誤校正:").grid(row=2, column=0, sticky="w")
        self.hs_ec = tk.StringVar(value=list(HS_EC)[0])
        ttk.Combobox(cf, textvariable=self.hs_ec, values=list(HS_EC), state="readonly",
                     width=30).grid(row=2, column=1, sticky="w", padx=4, pady=2)

        ttk.Label(cf, text="資料壓縮:").grid(row=3, column=0, sticky="w")
        self.hs_comp = tk.StringVar(value=list(HS_COMP)[0])
        ttk.Combobox(cf, textvariable=self.hs_comp, values=list(HS_COMP), state="readonly",
                     width=30).grid(row=3, column=1, sticky="w", padx=4, pady=2)

        ttk.Label(cf, text="將送出:").grid(row=4, column=0, sticky="w", pady=(6, 0))
        self.hs_preview = tk.StringVar()
        ttk.Label(cf, textvariable=self.hs_preview, font=("Consolas", 11, "bold")) \
            .grid(row=4, column=1, sticky="w", padx=4, pady=(6, 0))
        for v in (self.hs_speed, self.hs_fixed, self.hs_ec, self.hs_comp):
            v.trace_add("write", lambda *a: self._update_hs_preview())
        self._update_hs_preview()

        bf = ttk.Frame(cf)
        bf.grid(row=5, column=0, columnspan=2, sticky="w", pady=(8, 0))
        ttk.Button(bf, text="套用", command=self.apply_handshake).pack(side=tk.LEFT)
        ttk.Button(bf, text="存入數據機 (AT&W)...", command=self.save_handshake) \
            .pack(side=tk.LEFT, padx=6)

        ttk.Label(tab, foreground="#666", wraplength=440, justify="left", text=(
            "設定只對下一次連線有效，實際協商結果看連線時的 CONNECT 訊息。"
            "迴路測試 (AT&T1) 不會握手，看不出設定效果。"
            "錯誤校正選項的意義依常見慣例推斷，請以數據機手冊為準。"
            "「套用」只改目前設定，重開機或 ATZ 會恢復。")).pack(anchor="w", pady=(8, 0))

    def _update_hs_preview(self):
        self.hs_preview.set(build_handshake_cmd(
            self.hs_speed.get(), self.hs_fixed.get(), self.hs_ec.get(), self.hs_comp.get()))

    def _apply_preset(self, preset):
        _, speed, fixed, ec, comp = preset
        if speed is None:
            if self._require_connection():
                self.send_command("ATZ")  # warns if a call is online
                self.read_handshake()
            return
        self.hs_speed.set(speed)
        self.hs_fixed.set(fixed)
        self.hs_ec.set(ec)
        self.hs_comp.set(comp)
        self.apply_handshake()

    def apply_handshake(self):
        if not self._require_connection():
            return
        if self.modem.data_mode:
            self.send_command("AT")  # shows the "online" warning
            return
        cmd = self.hs_preview.get()

        def work():
            _, final = self.modem.command(cmd)
            return final, self.modem.query("AT&V", 10)

        def done(res):
            if isinstance(res, Exception):
                return
            final, lines = res
            if final != "OK":
                messagebox.showerror(APP_TITLE, f"數據機不接受 {cmd}\n回應：{final or '無回應'}")
            self._show_handshake(lines)

        self.run_bg(work, then=done)

    def read_handshake(self):
        if not self._require_connection() or self.modem.data_mode:
            return
        self.run_bg(lambda: self.modem.query("AT&V", 10), then=self._show_handshake)

    def _show_handshake(self, lines):
        if isinstance(lines, Exception) or not lines:
            self.hs_current.set("讀取失敗（數據機不支援 AT&V？）")
            return
        p = parse_active_profile(lines)
        if not p:
            self.hs_current.set("AT&V 的格式無法解析，請看右邊終端機的輸出。")
            return
        speed = p.get("%B", "%B?")[2:]
        mod = next((s[0].split("  ", 1)[1] for s in HS_SPEEDS
                    if s[1] == speed and s[2] == p.get("B", "B0")), "")
        neg = {"N0": "固定速度", "N1": "自動往下協商"}.get(p.get("N"), p.get("N", "?"))
        ec = next((k.split(" (")[0] for k, v in HS_EC.items() if v == p.get("\\N")),
                  p.get("\\N", "?"))
        comp = {"%C0": "壓縮關", "%C1": "壓縮開"}.get(p.get("%C"), p.get("%C", "?"))
        raw = " ".join(p.get(k, "") for k in ("N", "B", "%B", "\\N", "%C"))
        head = "固定" if p.get("N") == "N0" else "最高"
        self.hs_current.set(f"{head} {speed} bps {mod}，{neg}，{ec}，{comp}\n({raw})")

    def save_handshake(self):
        if not self._require_connection():
            return
        if messagebox.askyesno(APP_TITLE, "把數據機目前的全部設定存入設定檔 0 (AT&W)？\n"
                               "之後開機和 ATZ 都會載入這組設定。\n"
                               "要恢復出廠值可用 AT&F 再 AT&W。"):
            self.send_command("AT&W")

    # ------------------------------------------------------------- DTMF tab
    def _build_dtmf_tab(self, nb):
        tab = ttk.Frame(nb, padding=8)
        nb.add(tab, text="DTMF 旋律")
        self.dtmf_notes = None          # notes from the last loaded file
        self.dtmf_generated = None      # text we generated (to know if user edited it)
        self.dtmf_stop = threading.Event()
        self.dtmf_playing = False
        self.dtmf_line_ok_at = 0.0      # time of the last passed "no phone line" check

        src = ttk.LabelFrame(tab, text="來源", padding=6)
        src.pack(fill=tk.X)
        r1 = ttk.Frame(src)
        r1.pack(fill=tk.X)
        ttk.Button(r1, text="開啟音訊檔 (WAV / MIDI)...", command=self.dtmf_open) \
            .pack(side=tk.LEFT)
        ttk.Button(r1, text="範例：小綿羊", command=self.dtmf_demo).pack(side=tk.LEFT, padx=4)

        r2 = ttk.Frame(src)
        r2.pack(fill=tk.X, pady=(6, 0))
        ttk.Label(r2, text="WAV 分析:").pack(side=tk.LEFT)
        self.dtmf_mode = tk.StringVar(value="完整歌曲（抓主旋律）")
        ttk.Combobox(r2, textvariable=self.dtmf_mode, state="readonly", width=20,
                     values=["完整歌曲（抓主旋律）", "單一聲部（人聲、口哨、獨奏）"]) \
            .pack(side=tk.LEFT, padx=(2, 8))
        ttk.Label(r2, text="靈敏度:").pack(side=tk.LEFT)
        self.dtmf_sens = tk.StringVar(value="中")
        ttk.Combobox(r2, textvariable=self.dtmf_sens, values=list(dm.SENSITIVITY),
                     state="readonly", width=16).pack(side=tk.LEFT, padx=2)

        r3 = ttk.Frame(src)
        r3.pack(fill=tk.X, pady=(6, 0))
        ttk.Label(r3, text="範圍: 從").pack(side=tk.LEFT)
        self.dtmf_from = tk.StringVar(value="0")
        ttk.Spinbox(r3, from_=0, to=3600, increment=5, width=5, textvariable=self.dtmf_from) \
            .pack(side=tk.LEFT, padx=2)
        ttk.Label(r3, text="秒，長度").pack(side=tk.LEFT)
        self.dtmf_len = tk.StringVar(value="0")
        ttk.Spinbox(r3, from_=0, to=3600, increment=5, width=5, textvariable=self.dtmf_len) \
            .pack(side=tk.LEFT, padx=2)
        ttk.Label(r3, text="秒（0 = 到結尾）").pack(side=tk.LEFT)
        ttk.Button(r3, text="重新轉換", command=self.dtmf_reconvert).pack(side=tk.LEFT, padx=8)
        self.dtmf_info = tk.StringVar(value="MIDI 最準確。WAV 完整歌曲會抓主旋律（人聲或主奏），"
                                            "結果是近似值。")
        ttk.Label(tab, textvariable=self.dtmf_info, wraplength=440, justify="left",
                  foreground="#444").pack(anchor="w", pady=(4, 0))

        seq = ttk.LabelFrame(tab, text="按鍵序列（可直接編輯）", padding=6)
        seq.pack(fill=tk.BOTH, expand=True, pady=(6, 0))
        self.dtmf_text = tk.Text(seq, height=7, wrap=tk.CHAR, font=("Consolas", 11), undo=True)
        self.dtmf_text.pack(fill=tk.BOTH, expand=True)
        self.dtmf_text.bind("<KeyRelease>", lambda e: self._dtmf_update_estimate())
        ttk.Label(seq, foreground="#666", text=(
            "每個字元一格：0-9 * # A-D = 按鍵，- = 延長上一個音，, = 休止，空白換行忽略")) \
            .pack(anchor="w", pady=(4, 0))

        st = ttk.Frame(tab)
        st.pack(fill=tk.X, pady=(6, 0))
        ttk.Label(st, text="每格長度 (ms):").pack(side=tk.LEFT)
        self.dtmf_unit = tk.StringVar(value="150")
        ttk.Spinbox(st, from_=50, to=1000, increment=10, width=6, textvariable=self.dtmf_unit) \
            .pack(side=tk.LEFT, padx=(2, 12))
        self.dtmf_unit.trace_add("write", lambda *a: self._dtmf_update_estimate())
        ttk.Label(st, text="音量:").pack(side=tk.LEFT)
        self.dtmf_vol = tk.StringVar(value="High (L3)")
        ttk.Combobox(st, textvariable=self.dtmf_vol, values=list(SPEAKER_VOLUMES),
                     state="readonly", width=14).pack(side=tk.LEFT, padx=(2, 12))
        self.dtmf_abcd = tk.BooleanVar(value=False)
        ttk.Checkbutton(st, text="使用 A-D 鍵（16 音）", variable=self.dtmf_abcd,
                        command=self._dtmf_regenerate).pack(side=tk.LEFT)
        self.dtmf_skip = tk.BooleanVar(value=True)
        ttk.Checkbutton(tab, text="跟上節拍：來不及播的音直接略過（關閉則全部播完，但會越來越慢）",
                        variable=self.dtmf_skip).pack(anchor="w", pady=(4, 0))

        pl = ttk.Frame(tab)
        pl.pack(fill=tk.X, pady=(6, 0))
        self.dtmf_play_btn = ttk.Button(pl, text="▶ 播放", command=self.dtmf_play)
        self.dtmf_play_btn.pack(side=tk.LEFT)
        ttk.Button(pl, text="■ 停止", command=self.dtmf_stop_click).pack(side=tk.LEFT, padx=4)
        self.dtmf_status = tk.StringVar(value="")
        ttk.Label(pl, textvariable=self.dtmf_status).pack(side=tk.LEFT, padx=8)
        ttk.Label(tab, foreground="#a05000", wraplength=440, justify="left", text=(
            "播放 = 用數據機撥號。播放前會自動偵測撥號音，偵測到真的電話線就不會播放；"
            "播完會掛斷並恢復喇叭與 S11 設定。")).pack(anchor="w", pady=(6, 0))

    def _dtmf_unit_s(self):
        try:
            return max(0.05, min(1.0, int(self.dtmf_unit.get()) / 1000))
        except ValueError:
            return None

    def _dtmf_set_text(self, text):
        self.dtmf_text.delete("1.0", tk.END)
        self.dtmf_text.insert("1.0", text)
        self.dtmf_generated = text
        self._dtmf_update_estimate()

    def _dtmf_update_estimate(self):
        unit = self._dtmf_unit_s()
        text = self.dtmf_text.get("1.0", "end-1c")
        if unit is None or not text.strip():
            self.dtmf_status.set("")
            return
        try:
            events, _ = dm.parse_sequence(text)
        except ValueError as e:
            self.dtmf_status.set(str(e))
            return
        plan, dense = dm.plan_playback(events, unit)
        prep = dm.OFFHOOK_S + (0 if time.time() - self.dtmf_line_ok_at
                               <= self.LINE_CHECK_VALID_S else dm.LINE_CHECK_S)
        msg = f"{len(plan)} 個音，約 {dm.estimate_duration(plan):.0f} 秒（另加準備約 {prep:.0f} 秒）"
        if dense:
            msg += f"；{dense} 個音太密（間隔 < {dm.MIN_INTERVAL_MS} ms），會播得比較慢"
        self.dtmf_status.set(msg)

    def dtmf_demo(self):
        self.dtmf_notes = None
        self.dtmf_unit.set("150")
        self._dtmf_set_text(dm.DEMO_SEQUENCE)
        self.dtmf_info.set("範例：瑪莉有隻小綿羊（Do=1 Re=2 Mi=3 Sol=9）。")

    def dtmf_open(self):
        path = filedialog.askopenfilename(filetypes=[
            ("音訊 / MIDI", "*.wav *.mid *.midi"), ("WAV", "*.wav"),
            ("MIDI", "*.mid *.midi"), ("全部檔案", "*.*")])
        if path:
            self._dtmf_analyze(path)

    def _dtmf_analysis_key(self, path):
        """What the analysis result depends on (MIDI ignores the WAV options)."""
        if not path.lower().endswith(".wav"):
            return (path,)
        mode = "mix" if self.dtmf_mode.get().startswith("完整") else "solo"
        return (path, mode, dm.SENSITIVITY[self.dtmf_sens.get()])

    def _dtmf_analyze(self, path):
        name = os.path.basename(path)
        key = self._dtmf_analysis_key(path)
        self.dtmf_info.set(f"分析 {name} 中...")

        def progress(frac):
            self.events.put(("call", (self.dtmf_info.set, f"分析 {name} 中... {frac:.0%}")))

        def work():
            try:
                kw = {"mode": key[1], "voicing": key[2]} if len(key) > 1 else {}
                res = (path, key, dm.load_audio(path, progress, **kw))
            except Exception as e:  # bad file, numpy missing, ...
                res = e
            self.events.put(("call", (self._dtmf_loaded, res)))

        threading.Thread(target=work, daemon=True).start()

    def dtmf_reconvert(self):
        if not self.dtmf_notes:
            self.dtmf_info.set("請先開啟一個音訊檔。")
            return
        path, key, _ = self.dtmf_notes
        if self._dtmf_analysis_key(path) != key:
            self._dtmf_analyze(path)          # WAV options changed: analyse again
        else:
            self._dtmf_regenerate(new_unit=True)

    def _dtmf_loaded(self, res):
        if isinstance(res, Exception):
            msg = str(res)
            if isinstance(res, ImportError):
                msg = "分析 WAV 需要 numpy，請執行：uv sync"
            self.dtmf_info.set("載入失敗。")
            messagebox.showerror(APP_TITLE, msg)
            return
        path, key, notes = res
        if not notes:
            self.dtmf_info.set(f"{os.path.basename(path)}：找不到可用的旋律"
                               "（可能太小聲、是和弦或雜音太多）。")
            return
        self.dtmf_notes = (path, key, notes)
        self._dtmf_regenerate(force=True, new_unit=True)

    def _dtmf_range(self):
        try:
            return max(0.0, float(self.dtmf_from.get() or 0)), max(0.0, float(self.dtmf_len.get() or 0))
        except ValueError:
            return 0.0, 0.0

    def _dtmf_regenerate(self, force=False, new_unit=False):
        if not self.dtmf_notes:
            return
        if not force and self.dtmf_text.get("1.0", "end-1c") != self.dtmf_generated:
            if not messagebox.askyesno(APP_TITLE, "按鍵序列已被編輯過，要重新產生並覆蓋嗎？"):
                return
        path, _, all_notes = self.dtmf_notes
        name = os.path.basename(path)
        start, length = self._dtmf_range()
        notes = dm.clip_notes(all_notes, start, length)
        if not notes:
            song_end = all_notes[-1][0] + all_notes[-1][1]
            self.dtmf_info.set(f"{name}：這個範圍沒有音符（整首約 {song_end:.0f} 秒）。")
            return
        if new_unit:
            self.dtmf_unit.set(str(int(dm.auto_unit(notes) * 1000)))
        text, info = dm.notes_to_sequence(notes, self._dtmf_unit_s() or 0.15, self.dtmf_abcd.get())
        self._dtmf_set_text(text)
        dur = notes[-1][0] + notes[-1][1] - notes[0][0]
        rng = f"{start:.0f} 秒起 " if start or length else ""
        self.dtmf_info.set(
            f"{name}：{rng}{info['notes']} 個音，長 {dur:.0f} 秒，音域 {info['low']}–{info['high']}"
            f"（{info['distinct']} 種音高 → {info['keys']} 個按鍵）。")

    def dtmf_play(self):
        if self.dtmf_playing or not self._require_connection():
            return
        if self.modem.data_mode:
            self.send_command("AT")  # shows the "online" warning
            return
        unit = self._dtmf_unit_s()
        try:
            events, _ = dm.parse_sequence(self.dtmf_text.get("1.0", "end-1c"))
        except ValueError as e:
            messagebox.showerror(APP_TITLE, str(e))
            return
        if not events or unit is None:
            messagebox.showwarning(APP_TITLE, "沒有可播放的按鍵。")
            return
        plan, _ = dm.plan_playback(events, unit)
        self.dtmf_stop.clear()
        self.dtmf_playing = True
        self.dtmf_play_btn.state(["disabled"])
        self.line_state.set("播放 DTMF 旋律（摘機中）")
        vol = SPEAKER_VOLUMES[self.dtmf_vol.get()]
        self.run_bg(self._dtmf_play_worker, plan, "M2" + vol, self.dtmf_stop,
                    self.dtmf_skip.get(), then=self._dtmf_done)

    def dtmf_stop_click(self):
        if not self.dtmf_playing:
            return
        self.dtmf_stop.set()
        self.dtmf_status.set("停止中...")
        # A dial in progress (line check / going off-hook) is aborted by any character.
        if (self.modem.busy_cmd() or "").startswith("ATX") and self.modem.is_open:
            try:
                self.modem.write_raw(b"\r", "<abort>")
            except Exception:
                pass

    def _dtmf_progress(self, args):
        i, n, key = args
        self.dtmf_status.set(f"播放中 {i}/{n}  ♪ {key}")

    DIAL_BLOCKED_MSG = ("數據機暫時拒絕撥號（回應 ERROR）。\n"
                        "這台日本版數據機有連續撥號限制：短時間內撥號失敗太多次"
                        "（例如沒接電話線時的撥號音檢查），就會暫停撥號約 1～2 分鐘。\n"
                        "請稍等再播放。")
    LINE_CHECK_VALID_S = 180

    LATE_SKIP_S = 0.12

    def _dtmf_play_worker(self, plan, speaker, stop, skip_late=False):
        """Runs on the modem worker thread. Returns (played, total, stopped, skipped)."""
        m = self.modem
        # Safety: never "dial" a melody into a real phone line. Each check is a
        # failed call attempt (NO DIALTONE), which counts towards the modem's
        # redial limit, so a passed check is reused for a few minutes.
        if time.time() - self.dtmf_line_ok_at > self.LINE_CHECK_VALID_S:
            self.events.put(("call", (self.dtmf_status.set, "檢查電話線（撥號音）...")))
            _, final = m.command("ATX4DT;", 15)
            if stop.is_set():
                m.command("ATH0")
                return 0, len(plan), True, 0
            if not (final or "").startswith(("NO DIALTONE", "NO DIAL TONE")):
                m.command("ATH0")
                if final == "OK":
                    raise RuntimeError("偵測到撥號音：數據機接著真的電話線。\n"
                                       "請先拔掉電話線再播放，否則按鍵會被當成電話號碼撥出去。")
                if final == "ERROR":
                    raise RuntimeError(self.DIAL_BLOCKED_MSG)
                raise RuntimeError(f"撥號音安全檢查失敗（{final or '無回應'}），已取消播放。")
            self.dtmf_line_ok_at = time.time()

        prof = parse_active_profile(m.query("AT&V", 10) or [])
        s11 = m.query("ATS11?")
        restore = (f"AT{prof.get('X', 'X4')}{prof.get('M', 'M1')}{prof.get('L', 'L2')}"
                   f"S11={int(s11[0]) if s11 and s11[0].strip().isdigit() else 95}")
        played = skipped = 0
        try:
            m.command(f"AT{speaker}")
            self.events.put(("call", (self.dtmf_status.set, "摘機中...")))
            _, final = m.command("ATX3DT;", 15)          # go off-hook once
            if stop.is_set():
                return 0, len(plan), True, 0
            if final == "ERROR":
                raise RuntimeError(self.DIAL_BLOCKED_MSG)
            if final != "OK":
                raise RuntimeError(f"無法摘機：{final}")
            t0 = time.time()
            for i, (onset, tone, key) in enumerate(plan, 1):
                wait = t0 + onset - time.time()
                if wait > 0 and stop.wait(wait):
                    break
                if stop.is_set():
                    break
                if skip_late and wait < -self.LATE_SKIP_S and i < len(plan):
                    skipped += 1                       # too late: keep the tempo
                    continue
                _, final = m.command(f"ATS11={tone}DT{key};", 3, log=False)
                if final != "OK":
                    raise RuntimeError(f"第 {i} 個音失敗：{final}")
                played += 1
                self.events.put(("call", (self._dtmf_progress, (i, len(plan), key))))
        finally:
            if m.is_open:
                m.command("ATH0")
                m.command(restore)
        return played, len(plan), stop.is_set(), skipped

    def _dtmf_done(self, res):
        self.dtmf_playing = False
        self.dtmf_play_btn.state(["!disabled"])
        if isinstance(res, Exception):
            self._set_idle("DTMF 播放失敗")
            self.dtmf_status.set("播放失敗")
            messagebox.showerror(APP_TITLE, str(res))
            return
        played, total, stopped, skipped = res
        self._set_idle("DTMF 播放結束")
        msg = f"{'已停止' if stopped else '播放完畢'}：播了 {played}/{total} 個音"
        if skipped:
            msg += f"（{skipped} 個來不及，已略過）"
        self.dtmf_status.set(msg)

    # ------------------------------------------------------------ quick tab
    def _build_quick_tab(self, nb):
        tab = ttk.Frame(nb, padding=6)
        nb.add(tab, text="Commands")
        canvas = tk.Canvas(tab, highlightthickness=0)
        sb = ttk.Scrollbar(tab, orient=tk.VERTICAL, command=canvas.yview)
        inner = ttk.Frame(canvas)
        inner.bind("<Configure>", lambda e: canvas.configure(scrollregion=canvas.bbox("all")))
        canvas.create_window((0, 0), window=inner, anchor="nw")
        canvas.configure(yscrollcommand=sb.set)
        canvas.pack(side=tk.LEFT, fill=tk.BOTH, expand=True)
        sb.pack(side=tk.RIGHT, fill=tk.Y)

        cols = 4
        for title, cmds in QUICK_COMMANDS:
            lf = ttk.LabelFrame(inner, text=title, padding=4)
            lf.pack(fill=tk.X, pady=3, padx=2)
            for i, c in enumerate(cmds):
                ttk.Button(lf, text=c, width=13, command=lambda c=c: self.send_command(c)) \
                    .grid(row=i // cols, column=i % cols, padx=2, pady=2, sticky="ew")

        lf = ttk.LabelFrame(inner, text="My commands (double-click to send, saved automatically)",
                            padding=4)
        lf.pack(fill=tk.X, pady=3, padx=2)
        self.custom_list = tk.Listbox(lf, height=6, font=("Consolas", 10))
        self.custom_list.pack(fill=tk.X)
        self.custom_list.bind("<Double-Button-1>", self._send_custom)
        for c in self.custom_cmds:
            self.custom_list.insert(tk.END, c)
        row = ttk.Frame(lf)
        row.pack(fill=tk.X, pady=(4, 0))
        self.custom_entry = ttk.Entry(row, font=("Consolas", 10))
        self.custom_entry.pack(side=tk.LEFT, fill=tk.X, expand=True)
        self.custom_entry.bind("<Return>", lambda e: self._add_custom())
        ttk.Button(row, text="Add", command=self._add_custom).pack(side=tk.LEFT, padx=2)
        ttk.Button(row, text="Remove", command=self._remove_custom).pack(side=tk.LEFT)

    def _load_custom(self):
        try:
            with open(CUSTOM_FILE, encoding="utf-8") as f:
                return [str(c) for c in json.load(f)]
        except (OSError, ValueError):
            return []

    def _save_custom(self):
        try:
            with open(CUSTOM_FILE, "w", encoding="utf-8") as f:
                json.dump(self.custom_cmds, f, indent=2)
        except OSError as e:
            messagebox.showerror(APP_TITLE, f"Could not save custom commands:\n{e}")

    def _add_custom(self):
        c = self.custom_entry.get().strip()
        if c and c not in self.custom_cmds:
            self.custom_cmds.append(c)
            self.custom_list.insert(tk.END, c)
            self._save_custom()
        self.custom_entry.delete(0, tk.END)

    def _remove_custom(self):
        sel = self.custom_list.curselection()
        if sel:
            self.custom_cmds.pop(sel[0])
            self.custom_list.delete(sel[0])
            self._save_custom()

    def _send_custom(self, _event=None):
        sel = self.custom_list.curselection()
        if sel:
            self.send_command(self.custom_list.get(sel[0]))

    # ------------------------------------------------------------- info tab
    def _build_info_tab(self, nb):
        tab = ttk.Frame(nb, padding=8)
        nb.add(tab, text="Modem info")
        row = ttk.Frame(tab)
        row.pack(fill=tk.X)
        for text, cmds in [
            ("Identify", ["ATI0", "ATI1", "ATI2", "ATI3", "ATI4", "ATI5", "ATI6", "ATI7",
                          "AT+GMI", "AT+GMM", "AT+GMR"]),
            ("Current settings", ["AT&V"]),
            ("Last call stats", ["ATI11", "AT&V1", "AT#UD"]),
            ("Capabilities", ["AT+FCLASS=?", "AT+GCI?", "AT+GCI=?", "AT+MS=?"]),
        ]:
            ttk.Button(row, text=text, command=lambda c=cmds: self.collect_info(c)) \
                .pack(side=tk.LEFT, padx=(0, 4))
        ttk.Label(tab, text="Not every modem supports every command; unsupported ones show ERROR.",
                  foreground="#666").pack(anchor="w", pady=4)
        self.info_text = scrolledtext.ScrolledText(tab, wrap=tk.WORD, font=("Consolas", 9),
                                                   state=tk.DISABLED)
        self.info_text.pack(fill=tk.BOTH, expand=True)

    def collect_info(self, cmds):
        if not self._require_connection():
            return

        def work():
            out, unsupported = [], []
            for c in cmds:
                lines, final = self.modem.command(c)
                if final != "OK":
                    unsupported.append(c if final == "ERROR" else f"{c} ({final or 'timeout'})")
                    continue
                body = [l for l in lines if l != "OK"] or ["(no output)"]
                out.append(f"[{c}]")
                out.extend("  " + l for l in body)
                out.append("")
            if unsupported:
                out.append("此數據機不支援 / Not supported by this modem:")
                out.append("  " + ", ".join(unsupported))
            return "\n".join(out)

        def show(text):
            if isinstance(text, Exception):
                return
            self.info_text.config(state=tk.NORMAL)
            self.info_text.delete("1.0", tk.END)
            self.info_text.insert("1.0", text)
            self.info_text.config(state=tk.DISABLED)

        self.run_bg(work, then=show)

    # ----------------------------------------------------------- S-registers
    def _build_sreg_tab(self, nb):
        tab = ttk.Frame(nb, padding=8)
        nb.add(tab, text="S-registers")
        cols = ("reg", "desc", "value")
        self.sreg_tree = ttk.Treeview(tab, columns=cols, show="headings", height=14)
        for c, t, w in zip(cols, ("Reg", "Meaning", "Value"), (50, 290, 70)):
            self.sreg_tree.heading(c, text=t)
            self.sreg_tree.column(c, width=w, stretch=(c == "desc"))
        for n, d in S_REGISTERS:
            self.sreg_tree.insert("", tk.END, iid=str(n), values=(f"S{n}", d, ""))
        self.sreg_tree.pack(fill=tk.BOTH, expand=True)
        self.sreg_tree.bind("<<TreeviewSelect>>", self._sreg_selected)

        row = ttk.Frame(tab)
        row.pack(fill=tk.X, pady=(6, 0))
        ttk.Button(row, text="Read all", command=self.read_sregs).pack(side=tk.LEFT)
        ttk.Label(row, text="New value for selected:").pack(side=tk.LEFT, padx=(16, 4))
        self.sreg_value = ttk.Entry(row, width=6)
        self.sreg_value.pack(side=tk.LEFT)
        ttk.Button(row, text="Write", command=self.write_sreg).pack(side=tk.LEFT, padx=4)
        ttk.Button(row, text="Save to NVRAM (AT&W)",
                   command=lambda: self.send_command("AT&W")).pack(side=tk.LEFT)

    def _sreg_selected(self, _e=None):
        sel = self.sreg_tree.selection()
        if sel:
            self.sreg_value.delete(0, tk.END)
            self.sreg_value.insert(0, self.sreg_tree.set(sel[0], "value"))

    def read_sregs(self):
        if not self._require_connection():
            return

        def work():
            vals = {}
            for n, _ in S_REGISTERS:
                v = self.modem.query(f"ATS{n}?")
                vals[str(n)] = v[0].strip() if v else "n/a"
            return vals

        def show(vals):
            if isinstance(vals, Exception):
                return
            for n, v in vals.items():
                self.sreg_tree.set(n, "value", v)

        self.run_bg(work, then=show)

    def write_sreg(self):
        sel = self.sreg_tree.selection()
        v = self.sreg_value.get().strip()
        if not sel or not v.isdigit() or not self._require_connection():
            return
        n = sel[0]

        def work():
            self.modem.command(f"ATS{n}={v}")
            r = self.modem.query(f"ATS{n}?")
            return r[0].strip() if r else "n/a"

        self.run_bg(work, then=lambda r: None if isinstance(r, Exception)
                    else self.sreg_tree.set(n, "value", r))

    # ------------------------------------------------------------- terminal
    def _build_terminal(self, parent):
        self.term = scrolledtext.ScrolledText(parent, wrap=tk.WORD, font=("Consolas", 10),
                                              background="#1e1e1e", foreground="#d4d4d4",
                                              insertbackground="white", state=tk.DISABLED)
        self.term.pack(fill=tk.BOTH, expand=True)
        for tag, color in [("tx", "#4fc1ff"), ("rx", "#b5f0a0"), ("echo", "#707070"),
                           ("data", "#ffffff"), ("info", "#e5c07b"), ("err", "#f44747"),
                           ("urc", "#d670d6"), ("ts", "#6a6a6a")]:
            self.term.tag_config(tag, foreground=color)

        row = ttk.Frame(parent)
        row.pack(fill=tk.X, pady=(4, 0))
        self.mode_label = ttk.Label(row, text="CMD", width=5, anchor="center",
                                    background="#2d6cdf", foreground="white")
        self.mode_label.pack(side=tk.LEFT, padx=(0, 4), ipady=2)
        self.cmd_entry = ttk.Entry(row, font=("Consolas", 11))
        self.cmd_entry.pack(side=tk.LEFT, fill=tk.X, expand=True)
        self.cmd_entry.bind("<Return>", lambda e: self._send_from_entry())
        self.cmd_entry.bind("<Up>", lambda e: self._history(-1))
        self.cmd_entry.bind("<Down>", lambda e: self._history(1))
        ttk.Button(row, text="Send", command=self._send_from_entry).pack(side=tk.LEFT, padx=2)

        row = ttk.Frame(parent)
        row.pack(fill=tk.X, pady=(4, 0))
        self.ts_var = tk.BooleanVar(value=True)
        self.echo_var = tk.BooleanVar(value=False)
        ttk.Checkbutton(row, text="Timestamps", variable=self.ts_var).pack(side=tk.LEFT)
        ttk.Checkbutton(row, text="Show echo", variable=self.echo_var).pack(side=tk.LEFT, padx=8)
        ttk.Label(row, text="In DATA mode, typed text goes to the remote side.",
                  foreground="#666").pack(side=tk.LEFT, padx=8)
        ttk.Button(row, text="Save log...", command=self.save_log).pack(side=tk.RIGHT)
        ttk.Button(row, text="Clear", command=self.clear_log).pack(side=tk.RIGHT, padx=4)
        self.cmd_entry.focus_set()

    def _update_mode_label(self):
        if self.modem.data_mode:
            self.mode_label.config(text="DATA", background="#27ae60")
        else:
            self.mode_label.config(text="CMD", background="#2d6cdf")

    def _log(self, kind, text):
        if kind == "echo" and not self.echo_var.get():
            return
        prefix = {"tx": ">> ", "rx": "<< ", "echo": "   ", "urc": "<< ",
                  "info": "-- ", "err": "!! "}.get(kind, "")
        self.term.config(state=tk.NORMAL)
        line_start = self.term.index("end-1c").endswith(".0")
        if kind != "data":
            text = prefix + text + "\n"
            if not line_start:  # finish a partial line of remote data first
                self.term.insert(tk.END, "\n")
                line_start = True
        if self.ts_var.get() and line_start:
            self.term.insert(tk.END, datetime.datetime.now().strftime("%H:%M:%S.%f")[:-3] + " ", "ts")
        self.term.insert(tk.END, text, kind)
        lines = int(self.term.index("end-1c").split(".")[0])
        if lines > self.MAX_LOG_LINES:
            self.term.delete("1.0", f"{lines - self.MAX_LOG_LINES}.0")
        self.term.see(tk.END)
        self.term.config(state=tk.DISABLED)

    def clear_log(self):
        self.term.config(state=tk.NORMAL)
        self.term.delete("1.0", tk.END)
        self.term.config(state=tk.DISABLED)

    def save_log(self):
        path = filedialog.asksaveasfilename(
            defaultextension=".txt", filetypes=[("Text", "*.txt"), ("All files", "*.*")],
            initialfile=datetime.datetime.now().strftime("modem_log_%Y%m%d_%H%M%S.txt"))
        if path:
            with open(path, "w", encoding="utf-8") as f:
                f.write(self.term.get("1.0", tk.END))

    def _history(self, step):
        if not self.history:
            return "break"
        self.hist_pos = max(0, min(len(self.history), self.hist_pos + step))
        self.cmd_entry.delete(0, tk.END)
        if self.hist_pos < len(self.history):
            self.cmd_entry.insert(0, self.history[self.hist_pos])
        return "break"

    def _send_from_entry(self):
        text = self.cmd_entry.get()
        if not text.strip() or not self._require_connection():
            return
        if not self.history or self.history[-1] != text:
            self.history.append(text)
        self.hist_pos = len(self.history)
        self.cmd_entry.delete(0, tk.END)
        if self.modem.data_mode:
            try:
                self.modem.write_raw((text + self.modem.eol).encode("latin-1", "replace"), text)
            except Exception as e:
                self._log("err", str(e))
        else:
            self.send_command(text.strip())

    def send_command(self, cmd):
        if not self._require_connection():
            return
        if self.modem.data_mode:
            messagebox.showinfo(APP_TITLE, "The modem is online (DATA mode).\n"
                                "Use 'Escape (+++)' or 'Hang up' first to send AT commands.")
            return
        self.run_bg(self.modem.command, cmd)
        # ATZ / AT&F reload the profile, which turns hardware flow control back on
        if self.threewire_var.get() and re.match(r"AT(Z|&F)", cmd.upper()):
            self.run_bg(self.modem.command, "AT\\Q0")

    # ------------------------------------------------------- event plumbing
    def run_bg(self, fn, *args, then=None):
        """Run fn on the single modem worker thread; deliver result to `then` on the GUI thread."""
        def wrapper():
            try:
                res = fn(*args)
            except Exception as e:
                self.events.put(("err", str(e)))
                res = e
            if then:
                self.events.put(("call", (then, res)))
        self.worker.submit(wrapper)

    def _drain_events(self):
        try:
            for _ in range(500):
                kind, payload = self.events.get_nowait()
                if kind == "call":
                    fn, res = payload
                    fn(res)
                elif kind == "disconnected":
                    self.disconnect()
                else:
                    if kind == "rx":
                        kind = self._handle_result(payload)
                    self._log(kind, payload)
        except queue.Empty:
            pass
        self._update_mode_label()
        self.root.after(50, self._drain_events)

    def _handle_result(self, line):
        """Track call state from result codes / caller ID; returns the log tag."""
        if line == "RING":
            self.dtmf_line_ok_at = 0.0   # a phone line is connected: re-check before playing
            self.ring_count += 1
            self.last_ring = time.time()
            self.line_state.set(f"Ringing ({self.ring_count})")
            return "urc"
        m = re.match(r"^(NMBR|NAME|DATE|TIME|MESG|DDN_NMBR)\s*=\s*(.*)$", line)
        if m:
            key, val = m.group(1), m.group(2).strip()
            self.caller[key] = val
            if key in ("NMBR", "DDN_NMBR"):
                self.call_log.insert("", 0, values=(
                    datetime.datetime.now().strftime("%Y-%m-%d %H:%M:%S"), val, self.caller.get("NAME", "")))
                self.line_detail.set(f"Caller: {val}")
            elif key == "NAME":
                first = self.call_log.get_children()
                if first:
                    self.call_log.set(first[0], "name", val)
                self.line_detail.set(f"Caller: {self.caller.get('NMBR', '?')}  {val}")
            return "urc"
        if line.startswith("CONNECT"):
            self.ring_count = 0
            self.connect_info = line
            self.call_started = time.time()
            self.line_state.set("Connected - DATA mode")
            return "urc"
        if line.startswith(CALL_END):
            self.ring_count = 0
            self.caller = {}
            self._set_idle(line)
            return "urc"
        return "rx"

    # ------------------------------------------------------------ connection
    def refresh_ports(self):
        ports = sorted(list_ports.comports(), key=lambda p: p.device)
        values = [f"{p.device} - {p.description}" for p in ports]
        self.port_cb["values"] = values
        if values and not self.port_var.get():
            pick = next((v for v in values if v.startswith(DEFAULT_PORT + " ")), None) or \
                next((v for v in values if re.search(r"modem|fax|56k|v\.9", v, re.I)), values[0])
            self.port_var.set(pick)

    def toggle_connect(self):
        if self.modem.is_open:
            self.disconnect()
        else:
            self.connect()

    def connect(self):
        port = self.port_var.get().split(" - ")[0].strip()
        if not port:
            messagebox.showwarning(APP_TITLE, "Select a serial (COM) port.")
            return
        try:
            baud = int(self.baud_var.get())
        except ValueError:
            messagebox.showwarning(APP_TITLE, "Invalid baud rate.")
            return
        self.modem.eol = EOL_OPTIONS[self.eol_var.get()]
        try:
            self.modem.open(port, baud, self.rtscts_var.get())
        except Exception as e:
            hint = ("\n\nAccess denied usually means another program (PuTTY, a terminal, "
                    "a dialer) already has this port open. Close it and try again."
                    if "PermissionError" in str(e) or "denied" in str(e).lower() else "")
            messagebox.showerror(APP_TITLE, f"Could not open {port}:\n{e}{hint}")
            return
        self._set_connected(True, f"{port} @ {baud}")
        self._log("info", f"Opened {port} at {baud} baud.")
        self.dtmf_line_ok_at = 0.0

        def greet(res):
            if isinstance(res, Exception):
                return
            if res[1] != "OK":
                self._log("info", "Modem did not answer 'AT' with OK - check port, baud rate "
                                  "and that no other program (dialer, fax) is using it.")
            elif self.threewire_var.get():
                self.run_bg(self.modem.command, "AT\\Q0")
        self.run_bg(self.modem.command, "AT", then=greet)

    def disconnect(self):
        if self.modem.ser is not None:
            self.modem.close()
            self._log("info", "Port closed.")
        self._set_connected(False)
        self._set_idle()

    def _set_connected(self, on, text=""):
        if on:
            self.connect_btn.config(text="Close port")
            self.conn_label.config(text=f"● Open  {text}", foreground="#27ae60")
        else:
            self.connect_btn.config(text="Open port")
            self.conn_label.config(text="● Port closed", foreground="#c0392b")

    def _require_connection(self):
        if not self.modem.is_open:
            messagebox.showwarning(APP_TITLE, "The serial port is not open.")
            return False
        return True

    def on_close(self):
        if self.modem.data_mode and not messagebox.askyesno(
                APP_TITLE, "A call is still connected. Close anyway?\n"
                           "(Closing the port drops DTR, which normally hangs up.)"):
            return
        self.modem.close()
        self.worker.shutdown(wait=False, cancel_futures=True)
        self.root.destroy()


def main():
    root = tk.Tk()
    try:
        ttk.Style().theme_use("vista")
    except tk.TclError:
        pass
    ModemGUI(root)
    root.mainloop()


if __name__ == "__main__":
    main()
