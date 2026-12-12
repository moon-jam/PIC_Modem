"""
Turn audio (WAV / MIDI) into DTMF "melodies" that a modem can play on its speaker.

A melody is written as a sequence string where every character is one time slot:
    0-9 * # A-D   a key press (note onset)
    -             hold the previous note one more slot
    , or .        rest (silence)
    whitespace    ignored (for readability)
e.g. "3-2-1-2-3-3-3---" = the first bar of "Mary had a little lamb".

DTMF keys are dual tones, not musical notes. The keys are ordered from low to
high by their average frequency, and melody pitches are mapped onto that scale
proportionally, so the contour (up / down) is kept but intervals are not exact.
"""

import bisect
import math
import struct
import wave

KEY_FREQS = {
    "1": (697, 1209), "2": (697, 1336), "3": (697, 1477), "A": (697, 1633),
    "4": (770, 1209), "5": (770, 1336), "6": (770, 1477), "B": (770, 1633),
    "7": (852, 1209), "8": (852, 1336), "9": (852, 1477), "C": (852, 1633),
    "*": (941, 1209), "0": (941, 1336), "#": (941, 1477), "D": (941, 1633),
}

# Measured on the WS-2814EM4: each "ATS11=<ms>DT<key>;" takes 2*S11 + ~130 ms,
# S11 is clamped by the modem to 50..255 ms, max 51 digits per dial command,
# going off-hook takes ~3.6 s.
OVERHEAD_MS = 130
MIN_TONE_MS = 50
MAX_TONE_MS = 255
OFFHOOK_S = 3.6
LINE_CHECK_S = 8.0          # ATX4DT; until NO DIALTONE (measured 4-8 s)
MIN_INTERVAL_MS = 2 * MIN_TONE_MS + OVERHEAD_MS

NOTE_NAMES = ["C", "C#", "D", "D#", "E", "F", "F#", "G", "G#", "A", "A#", "B"]

# "Mary had a little lamb", 2 slots per quarter note (use ~150 ms per slot)
DEMO_SEQUENCE = ("3-2-1-2-3-3-3--- 2-2-2--- 3-9-9--- "
                 "3-2-1-2-3-3-3-3- 2-2-3-2-1-------")


def key_scale(use_abcd=False):
    """DTMF keys sorted from lowest to highest perceived pitch."""
    keys = [k for k in KEY_FREQS if use_abcd or k not in "ABCD"]
    return sorted(keys, key=lambda k: sum(KEY_FREQS[k]))


def midi_name(m):
    return f"{NOTE_NAMES[m % 12]}{m // 12 - 1}"


# ---------------------------------------------------------------------------
# Loading
# ---------------------------------------------------------------------------
SENSITIVITY = {"低（只抓明顯的旋律）": 0.6, "中": 0.4, "高（盡量不留空白）": 0.25}


def load_audio(path, progress=None, mode="mix", voicing=0.4):
    """Return a monophonic note list [(start_s, dur_s, midi_pitch), ...].
    mode / voicing apply to WAV only: mode "mix" (full song) or "solo"
    (single voice); voicing = melody sensitivity for "mix" (lower = more notes)."""
    low = path.lower()
    if low.endswith((".mid", ".midi")):
        return load_midi(path)
    if low.endswith(".wav"):
        return load_wav(path, progress, mode, voicing)
    raise ValueError("只支援 WAV 和 MIDI (.mid) 檔。MP3 等格式請先轉成 WAV。")


def _vlq(data, p):
    value = 0
    while True:
        b = data[p]
        p += 1
        value = (value << 7) | (b & 0x7F)
        if not b & 0x80:
            return value, p


def load_midi(path):
    with open(path, "rb") as f:
        data = f.read()
    if data[:4] != b"MThd":
        raise ValueError("這不是 MIDI 檔。")
    hlen = struct.unpack(">I", data[4:8])[0]
    _fmt, _ntrk, division = struct.unpack(">HHH", data[8:14])
    pos = 8 + hlen
    events = []                 # (tick, order, kind, note, channel)
    tempos = [(0, 500000)]      # (tick, microseconds per quarter note)

    while pos + 8 <= len(data):
        cid = data[pos:pos + 4]
        clen = struct.unpack(">I", data[pos + 4:pos + 8])[0]
        pos += 8
        end = min(pos + clen, len(data))
        if cid != b"MTrk":
            pos = end
            continue
        tick, status, p = 0, 0, pos
        try:
            while p < end:
                delta, p = _vlq(data, p)
                tick += delta
                b = data[p]
                if b == 0xFF:                       # meta event
                    mtype = data[p + 1]
                    ln, p = _vlq(data, p + 2)
                    if mtype == 0x51 and ln == 3:
                        tempos.append((tick, int.from_bytes(data[p:p + 3], "big")))
                    p += ln
                    if mtype == 0x2F:
                        break
                    continue
                if b in (0xF0, 0xF7):               # sysex
                    ln, p = _vlq(data, p + 1)
                    p += ln
                    status = 0
                    continue
                if b & 0x80:
                    status = b
                    p += 1
                elif not status:
                    raise ValueError("MIDI 資料格式錯誤")
                kind, ch = status & 0xF0, status & 0x0F
                if kind in (0xC0, 0xD0):
                    p += 1
                    continue
                d1, d2 = data[p], data[p + 1]
                p += 2
                if kind == 0x90 and d2 > 0:
                    events.append((tick, 1, "on", d1, ch))
                elif kind == 0x80 or (kind == 0x90 and d2 == 0):
                    events.append((tick, 0, "off", d1, ch))
        except IndexError:
            pass                                    # truncated track: keep what we have
        pos = end

    if division & 0x8000:                           # SMPTE time
        fps = 256 - (division >> 8)
        tpf = division & 0xFF

        def sec(t):
            return t / (fps * tpf)
    else:
        tempos.sort(key=lambda x: x[0])
        seg_ticks, segs = [], []
        cur_tick, cur_sec, spt = 0, 0.0, 0.5 / division
        for t, us in tempos:
            cur_sec += (t - cur_tick) * spt
            cur_tick = t
            spt = us / 1e6 / division
            seg_ticks.append(t)
            segs.append((t, cur_sec, spt))

        def sec(t):
            t0, s0, sp = segs[bisect.bisect_right(seg_ticks, t) - 1]
            return s0 + (t - t0) * sp

    events.sort(key=lambda e: (e[0], e[1]))
    active, notes = {}, []
    for tick, _, kind, n, ch in events:
        if ch == 9:                                 # General MIDI drums
            continue
        if kind == "on":
            active.setdefault((ch, n), []).append(tick)
        else:
            starts = active.get((ch, n))
            if starts:
                t0 = starts.pop(0)
                notes.append((sec(t0), sec(tick) - sec(t0), n))
    return skyline([n for n in notes if n[1] > 0.02])


def skyline(notes, chord_window=0.03):
    """Reduce polyphony to a single line: keep the highest note of each onset
    and cut every note at the start of the next one."""
    notes = sorted(notes, key=lambda n: (n[0], -n[2]))
    mono = []
    for n in notes:
        if mono and n[0] - mono[-1][0] < chord_window:
            continue                                # same onset, lower note
        mono.append(list(n))
    for a, b in zip(mono, mono[1:]):
        a[1] = min(a[1], b[0] - a[0])
    return [tuple(n) for n in mono if n[1] > 0.02]


def _read_wav(path):
    import numpy as np
    try:
        with wave.open(path, "rb") as w:
            nch, sw, sr, n = w.getnchannels(), w.getsampwidth(), w.getframerate(), w.getnframes()
            raw = w.readframes(n)
    except wave.Error as e:
        raise ValueError(f"無法讀取這個 WAV 檔（{e}）。請轉成 16-bit PCM WAV。")
    if sw == 1:
        x = (np.frombuffer(raw, np.uint8).astype(np.float64) - 128) / 128
    elif sw == 2:
        x = np.frombuffer(raw, "<i2").astype(np.float64) / 32768
    elif sw == 3:
        b = np.frombuffer(raw, np.uint8).reshape(-1, 3).astype(np.int32)
        v = b[:, 0] | (b[:, 1] << 8) | (b[:, 2] << 16)
        v = np.where(v & 0x800000, v - 0x1000000, v)
        x = v.astype(np.float64) / 8388608
    elif sw == 4:
        x = np.frombuffer(raw, "<i4").astype(np.float64) / 2147483648
    else:
        raise ValueError(f"不支援 {sw * 8}-bit WAV。")
    x = x[: len(x) - len(x) % nch].reshape(-1, nch).mean(axis=1)
    return x, float(sr)


def _yin(x, sr, hop, win, fmin=70.0, fmax=1500.0, progress=None):
    """Vectorised YIN pitch tracker. Returns (f0 per frame, 0 = unvoiced; rms per frame)."""
    import numpy as np
    tau_min = max(2, int(sr / fmax))
    tau_max = min(win // 2, int(sr / fmin))
    n_frames = 1 + (len(x) - win) // hop if len(x) >= win else 0
    f0, rms = np.zeros(n_frames), np.zeros(n_frames)
    nfft = 1 << (2 * win - 1).bit_length()
    taus = np.arange(1, tau_max + 1)
    for b0 in range(0, n_frames, 256):
        idx = np.arange(b0, min(b0 + 256, n_frames))
        frames = np.stack([x[i * hop:i * hop + win] for i in idx])
        frames = frames - frames.mean(axis=1, keepdims=True)
        rms[idx] = np.sqrt((frames ** 2).mean(axis=1))
        spec = np.fft.rfft(frames, nfft)
        acf = np.fft.irfft(spec * np.conj(spec), nfft)[:, :tau_max + 1]
        sq = np.cumsum(frames ** 2, axis=1)
        e1 = sq[:, win - taus - 1]
        e2 = sq[:, -1:] - sq[:, taus - 1]
        d = e1 + e2 - 2 * acf[:, 1:tau_max + 1]
        cmnd = d * taus / np.maximum(np.cumsum(d, axis=1), 1e-12)
        lo = tau_min - 1
        for row, i in enumerate(idx):
            c = cmnd[row]
            cand = np.nonzero(c[lo:] < 0.15)[0]
            if cand.size:
                k = lo + int(cand[0])
                while k + 1 < len(c) and c[k + 1] < c[k]:
                    k += 1
            else:
                k = lo + int(np.argmin(c[lo:]))
                if c[k] > 0.35:
                    continue
            shift = 0.0
            if 0 < k < len(c) - 1:
                den = c[k - 1] - 2 * c[k] + c[k + 1]
                if den:
                    shift = 0.5 * (c[k - 1] - c[k + 1]) / den
            f0[i] = sr / (k + 1 + shift)
        if progress:
            progress(min(1.0, (b0 + 256) / max(1, n_frames)))
    return f0, rms


def _segment(pitch, strength, frame_s, min_len_s, onset_ratio):
    """Frame pitches (-1 = unvoiced) -> notes. A rise in `strength` while the
    pitch stays the same starts a new (repeated) note."""
    import numpy as np
    sm = pitch.copy()
    for i in range(2, len(pitch) - 2):           # 5-frame median filter
        sm[i] = sorted(pitch[i - 2:i + 3])[2]
    notes, start, cur = [], None, -1
    n = len(sm)
    for i in range(n + 1):
        p = sm[i] if i < n else -1
        onset = (i < n and i >= 3 and p >= 0 and p == cur
                 and strength[i] > onset_ratio * np.min(strength[i - 3:i]) + 1e-12)
        if p != cur or onset:
            if cur >= 0 and start is not None:
                notes.append((start * frame_s, (i - start) * frame_s, int(cur)))
            start, cur = i, p
    return [nt for nt in notes if nt[1] >= min_len_s and 24 <= nt[2] <= 108]


def _melody_from_mix(x, sr, progress=None, lo_midi=48, hi_midi=84,
                     voicing=0.6, onset_ratio=1.8):
    """Predominant-melody extraction for full mixes (vocals + band):
    whitened STFT -> harmonic-summation salience over a vocal/lead pitch range
    -> sub-octave suppression -> Viterbi smoothing -> voicing -> notes."""
    import numpy as np
    n_fft = 4096 if sr > 16000 else 2048
    hop = int(round(sr * 0.02))                   # 20 ms frames
    bin_hz = sr / n_fft
    win = np.hanning(n_fft)
    step = 1 / 3                                  # candidate grid: 1/3 semitone
    cand = np.arange(lo_midi, hi_midi + 12 + 1e-9, step)   # +1 octave for sub-octave check
    f0 = 440.0 * 2 ** ((cand - 69) / 12)
    harm = np.arange(1, 11)
    freqs = f0[:, None] * harm[None, :]
    weights = np.where(freqs < 5000, 0.85 ** (harm - 1), 0.0)[None, :, :]
    idx = np.clip(np.round(freqs / bin_hz).astype(int), 1, n_fft // 2 - 1)

    if len(x) < n_fft:
        return []
    frames_all = np.lib.stride_tricks.sliding_window_view(x, n_fft)[::hop]
    T = len(frames_all)
    sal = np.zeros((T, len(cand)))
    for b0 in range(0, T, 256):
        fr = frames_all[b0:b0 + 256] * win
        mag = np.abs(np.fft.rfft(fr, axis=1)) ** 0.5
        # whitening: keep only what sticks out above the local spectral mean (~220 Hz wide)
        k = max(3, int(220 / bin_hz) | 1)
        cs = np.cumsum(np.pad(mag, ((0, 0), (k // 2 + 1, k // 2)), mode="edge"), axis=1)
        env = (cs[:, k:] - cs[:, :-k]) / k
        peak = np.maximum(mag / (env[:, :mag.shape[1]] + 1e-9) - 1.0, 0.0)
        peak3 = np.maximum(np.maximum(np.roll(peak, 1, axis=1), peak), np.roll(peak, -1, axis=1))
        sal[b0:b0 + 256] = (peak3[:, idx] * weights).sum(axis=2)
        if progress:
            progress(0.8 * min(1.0, (b0 + 256) / T))

    oct_up = int(round(12 / step))
    n_c = int(round((hi_midi - lo_midi) / step)) + 1
    s = sal[:, :n_c] - 0.6 * sal[:, oct_up:oct_up + n_c]     # suppress sub-octave errors
    s = np.maximum(s, 0)
    frame_max = s.max(axis=1)
    norm = s / (frame_max[:, None] + 1e-12)
    logobs = np.log(np.maximum(norm, 1e-3))

    # Viterbi: penalise pitch jumps (0.25 per semitone)
    d = np.arange(n_c)
    trans = -0.25 * np.abs(d[:, None] - d[None, :]) * step
    score = logobs[0].copy()
    back = np.zeros((T, n_c), dtype=np.int32)
    for t in range(1, T):
        c = score[:, None] + trans
        back[t] = np.argmax(c, axis=0)
        score = c[back[t], d] + logobs[t]
    path = np.empty(T, dtype=int)
    path[-1] = int(np.argmax(score))
    for t in range(T - 1, 0, -1):
        path[t - 1] = back[t, path[t]]
    if progress:
        progress(0.95)

    path_sal = s[np.arange(T), path]
    voiced = path_sal > voicing * np.percentile(path_sal, 90)
    pitch = np.where(voiced, np.round(cand[path]).astype(int), -1)
    notes = _segment(pitch, path_sal, hop / sr, 0.08, onset_ratio)

    # fold outliers to within an octave of the median (DTMF has only 12-16 "pitches")
    if notes:
        med = sorted(n[2] for n in notes)[len(notes) // 2]
        folded = []
        for st, du, p in notes:
            while p > med + 12:
                p -= 12
            while p < med - 12:
                p += 12
            folded.append((st, du, p))
        notes = folded
    return notes


def load_wav(path, progress=None, mode="mix", voicing=0.4):
    """WAV -> note list.
    mode="mix":  full song (vocals + band): extract the predominant melody.
    mode="solo": a single voice / instrument (singing, whistling, solo melody)."""
    import numpy as np
    x, sr = _read_wav(path)
    if len(x) < sr * 0.2:
        raise ValueError("音訊太短。")
    if mode == "mix":
        factor = max(1, int(sr // 20000))         # 44.1/48 kHz -> 22.05/24 kHz
        if factor > 1:
            x = x[: len(x) - len(x) % factor].reshape(-1, factor).mean(axis=1)
            sr /= factor
        return _melody_from_mix(x, sr, progress, voicing=voicing)
    factor = max(1, int(sr // 16000))               # downsample to ~16-24 kHz
    if factor > 1:
        x = x[: len(x) - len(x) % factor].reshape(-1, factor).mean(axis=1)
        sr /= factor
    hop = max(1, int(sr * 0.01))                    # 10 ms frames
    win = 1024 if sr <= 24000 else 2048
    f0, rms = _yin(x, sr, hop, win, progress=progress)
    if not len(f0):
        return []

    thr = 0.1 * np.percentile(rms, 95)
    pitch = np.full(len(f0), -1)
    ok = (f0 > 0) & (rms > thr)
    pitch[ok] = np.round(69 + 12 * np.log2(f0[ok] / 440.0)).astype(int)
    return _segment(pitch, rms, hop / sr, 0.06, 1.8)


# ---------------------------------------------------------------------------
# Notes <-> sequence text
# ---------------------------------------------------------------------------
def auto_unit(notes):
    """A slot length (seconds) that resolves most of the rhythm."""
    starts = [n[0] for n in notes]
    iois = sorted(b - a for a, b in zip(starts, starts[1:]) if b - a > 0.03)
    if not iois:
        return 0.15
    u = iois[len(iois) // 4]                        # 25th percentile
    return round(min(0.6, max(0.08, u)), 2)


def clip_notes(notes, start_s=0.0, length_s=0.0):
    """Notes starting inside [start_s, start_s + length_s); length 0 = to the end."""
    end = start_s + length_s if length_s > 0 else float("inf")
    return [n for n in notes if start_s <= n[0] < end]


def notes_to_sequence(notes, unit, use_abcd=False):
    """Quantise notes to a slot grid and map pitches to DTMF keys.
    Returns (sequence_text, info dict)."""
    if not notes:
        return "", {"notes": 0}
    scale = key_scale(use_abcd)
    pitches = sorted({n[2] for n in notes})
    lo, hi = pitches[0], pitches[-1]
    span = hi - lo

    def key_for(p):
        return scale[0 if span == 0 else round((p - lo) * (len(scale) - 1) / span)]

    t0 = notes[0][0]
    onsets, last = [], -1
    for st, _, _ in notes:
        s = max(int(round((st - t0) / unit)), last + 1)
        onsets.append(s)
        last = s
    lengths = []
    for i, (st, dur, _) in enumerate(notes):
        ln = max(1, int(round(dur / unit)))
        if i + 1 < len(notes):
            ln = min(ln, onsets[i + 1] - onsets[i])
        lengths.append(ln)

    total = onsets[-1] + lengths[-1]
    cells = [","] * total
    for s, ln, (_, _, p) in zip(onsets, lengths, notes):
        cells[s] = key_for(p)
        for j in range(s + 1, s + ln):
            cells[j] = "-"
    text = "".join(cells)
    groups = [text[i:i + 16] for i in range(0, len(text), 16)]
    lines = [" ".join(groups[i:i + 4]) for i in range(0, len(groups), 4)]
    mapping = {midi_name(p): key_for(p) for p in pitches}
    return "\n".join(lines), {"notes": len(notes), "low": midi_name(lo),
                              "high": midi_name(hi), "distinct": len(pitches),
                              "keys": len(scale), "mapping": mapping}


def parse_sequence(text):
    """Return ([(slot, length_slots, key), ...], total_slots)."""
    events, slot, cur = [], 0, None
    for i, ch in enumerate(text):
        if ch.isspace():
            continue
        c = ch.upper()
        if c in KEY_FREQS:
            cur = [slot, 1, c]
            events.append(cur)
        elif c == "-":
            if cur is not None:
                cur[1] += 1
        elif c in ",.":
            cur = None
        else:
            raise ValueError(f"第 {i + 1} 個字元「{ch}」無效。可用：0-9 * # A-D（按鍵）、-（延長）、,（休止）")
        slot += 1
    return [tuple(e) for e in events], slot


def plan_playback(events, unit):
    """Return ([(onset_s, tone_ms, key), ...], number_of_too_dense_notes)."""
    plan, dense = [], 0
    for j, (s, ln, key) in enumerate(events):
        nxt = events[j + 1][0] if j + 1 < len(events) else s + ln
        interval_ms = (nxt - s) * unit * 1000
        tone = min(ln * unit * 1000 * 0.9, (interval_ms - OVERHEAD_MS) / 2)
        tone = int(max(MIN_TONE_MS, min(MAX_TONE_MS, tone)))
        if j + 1 < len(events) and interval_ms < MIN_INTERVAL_MS:
            dense += 1
        plan.append((s * unit, tone, key))
    return plan, dense


def estimate_duration(plan):
    """Seconds of playback after going off-hook (late notes push the rest back)."""
    t = 0.0
    for onset, tone, _ in plan:
        t = max(t, onset) + (2 * tone + OVERHEAD_MS) / 1000
    return t
