"""Lay out the PIC modem on full-size breadboards inside pic_modem.kicad_pcb.

Usage:
    python3 breadboard.py footprint <lib.pretty>        write Breadboard_830.kicad_mod
    python3 breadboard.py layout <in.kicad_pcb> <out> [--reroute]
        place the parts, keep the jumpers on the board that still join their net (all of them are
        rerouted with --reroute), route the missing ones, write the 3D models, and run KiCad DRC
    python3 breadboard.py ibom <board.kicad_pcb>
        write <board dir>/bom/ibom.html with Interactive HTML BOM, tracks colored by wire group

The input board must already hold every footprint with its nets
(Tools > Update PCB from Schematic). Each breadboard is a board-only footprint
(BB1, BB2, ...); move it in KiCad and rerun to keep the parts on it.
PLACE is the hand layout: the hole that pad 1 goes into, the rotation, and
holes for legs that are bent to fit. OFFBOARD parts sit beside a board and
connect with Dupont leads. The script derives every other leg, routes the
missing wires as copper, and runs KiCad DRC on the result.
"""
import json, math, os, re, sys, uuid

P = 2.54
COLS = 63
ROW_Y = {r: i * P for i, r in enumerate("abcde")}
ROW_Y.update({r: 17.78 + i * P for i, r in enumerate("fghij")})
RAILS = {"T+": -7.62, "T-": -5.08, "B-": 33.02, "B+": 35.56}
ROW_Y.update(RAILS)
RAIL_COLS = [c for g in range(10) for c in range(2 + 6 * g, 7 + 6 * g)]
BODY = (-3.81, -13.33, 161.29, 41.27)  # 165.1 x 54.6 mm, origin at hole a1
FP_NAME = "pic_modem:Breadboard_830"

# ref -> title, rail nets, default position of hole a1 on the A2 sheet
R5V = {"T+": "+5V", "T-": "GND", "B-": "GND", "B+": "+5V"}
BOARDS = {
    "BB1": ("MCU", R5V, (40, 45)),
    "BB2": ("RX", R5V, (40, 113)),
    "BB3": ("TX", R5V, (40, 181)),
    "BB4": ("Line", {"T+": "+5V", "T-": "GND", "B-": "GND_12V", "B+": "+12V"}, (40, 249)),
}

# ref -> (board, col, row of pad 1, rotation, {pad: (col, row)} for bent legs)
PLACE = {
    # MCU
    "J1": ("BB1", 3, "c", 90, {}),
    "J2": ("BB1", 9, "c", 90, {}),
    "U1": ("BB1", 20, "h", 90, {}),
    "R1": ("BB1", 20, "B+", 90, {}),
    "Y1": ("BB1", 32, "i", 0, {"2": (33, "i")}),
    "C1": ("BB1", 32, "j", 180, {}),
    "C2": ("BB1", 33, "j", 270, {"2": (33, "B-")}),
    "C4": ("BB1", 30, "B-", 90, {}),
    "C3": ("BB1", 28, "T-", 270, {}),
    "R2": ("BB1", 44, "c", 0, {}),
    "D1": ("BB1", 48, "a", 180, {}),
    "R3": ("BB1", 44, "h", 0, {}),
    "D2": ("BB1", 48, "j", 180, {}),
    # RX: band-pass stage 1 (bottom) and 2 (top), U3, line monitor, comparator
    "R15": ("BB2", 18, "j", 0, {}),
    "C15": ("BB2", 21, "h", 0, {}),
    "C16": ("BB2", 24, "g", 0, {}),
    "R16": ("BB2", 26, "i", 180, {}),
    "R17": ("BB2", 24, "j", 0, {}),
    "R18": ("BB2", 23, "f", 90, {}),
    "R19": ("BB2", 22, "a", 0, {}),
    "C18": ("BB2", 23, "b", 0, {"2": (26, "b")}),
    "C17": ("BB2", 23, "c", 0, {}),
    "R20": ("BB2", 23, "d", 180, {}),
    "U3": ("BB2", 31, "e", 270, {}),
    "C13": ("BB2", 28, "T+", 270, {"2": (28, "T-")}),
    "C12": ("BB2", 31, "c", 0, {}),
    "R11": ("BB2", 32, "e", 270, {}),
    "BZ1": ("BB2", 32, "i", 270, {}),
    "R21": ("BB2", 40, "c", 0, {}),
    "U4": ("BB2", 45, "e", 270, {}),
    "R22": ("BB2", 43, "b", 0, {}),
    "R23": ("BB2", 45, "T+", 270, {}),
    "C14": ("BB2", 47, "B+", 90, {"2": (47, "B-")}),
    # TX: VREF divider, U2, Sallen-Key and RC filter, hybrid
    "R4": ("BB3", 32, "B+", 90, {}),
    "R5": ("BB3", 29, "i", 270, {}),
    "C5": ("BB3", 27, "j", 270, {}),
    "U2": ("BB3", 30, "f", 90, {}),
    "C9": ("BB3", 33, "T+", 270, {"2": (33, "T-")}),
    "R8": ("BB3", 37, "h", 180, {}),
    "C7": ("BB3", 37, "i", 180, {}),
    "C8": ("BB3", 34, "j", 270, {}),
    "R7": ("BB3", 40, "j", 180, {}),
    "RV1": ("BB3", 41, "g", 0, {}),
    "C6": ("BB3", 41, "j", 270, {}),
    "R6": ("BB3", 44, "i", 180, {}),
    "R13": ("BB3", 38, "a", 180, {}),
    "R9": ("BB3", 38, "c", 0, {}),
    "R14": ("BB3", 40, "e", 0, {}),
    "RV2": ("BB3", 43, "b", 180, {}),
    # Line: relay driver (top, 5 V) and line feeder (bottom, 12 V)
    "Q1": ("BB4", 49, "e", 0, {"2": (50, "e"), "3": (51, "e")}),
    "R12": ("BB4", 50, "b", 90, {}),
    "D3": ("BB4", 51, "T+", 270, {}),
    "R10": ("BB4", 53, "c", 180, {}),
    "C10": ("BB4", 56, "T+", 270, {}),
    "C11": ("BB4", 58, "c", 0, {}),
    "J5": ("BB4", 40, "g", 90, {}),
    "D4": ("BB4", 40, "B+", 90, {}),
    "C19": ("BB4", 44, "B+", 90, {}),
    "U5": ("BB4", 48, "h", 0, {}),
    "R24": ("BB4", 49, "j", 0, {}),
}

# what each part of a board does: (board, first column, last column, label above or below the board)
REGIONS = [
    ("BB1", 1, 12, "top", "USB-UART, ICSP"), ("BB1", 19, 40, "top", "PIC18F4520"),
    ("BB1", 43, 49, "top", "Status LEDs"), ("BB1", 28, 33, "bot", "Crystal"),
    ("BB2", 20, 27, "top", "Band-pass stage 2"), ("BB2", 29, 36, "top", "Line monitor"),
    ("BB2", 39, 48, "top", "Comparator"), ("BB2", 17, 27, "bot", "Band-pass stage 1"),
    ("BB2", 29, 35, "bot", "Buzzer"),
    ("BB3", 34, 46, "top", "Hybrid"), ("BB3", 26, 33, "bot", "VREF"), ("BB3", 34, 45, "bot", "TX filter"),
    ("BB4", 48, 58, "top", "Hook relay driver"), ("BB4", 39, 53, "bot", "12 V line feeder"),
]
LABEL_LAYER = "F.SilkS"

# ref -> (board, x, y, rotation) relative to hole a1; wired with Dupont leads
OFFBOARD = {
    "T1": ("BB3", 182, 22, 0),
    "K1": ("BB4", 182, 2, 0),
    "J3": ("BB4", 186, 24, 0),
}

# parts with no stock 3D model get a plain box over their courtyard: ref -> (height mm, colour)
BOX_MODELS = {"T1": (12.0, (70, 70, 70)), "J3": (13.0, (225, 225, 220))}

# The 22p caps stand next to the upright HC-49 can; only the courtyard margins touch.
ALLOWED_OVERLAPS = {"C1/Y1", "C2/Y1", "U1/Y1"}  # the crystal can clears the DIP pins by 0.2 mm
# Axial parts in neighbouring rows share 0.46 mm of courtyard margin; the bodies still fit.
TOL = 0.5

# wire colour groups; each group is drawn on its own user layer
POWER = {"+5V", "+12V"}
GROUND = {"GND", "GND_12V"}
DIGITAL = {"/HOOK", "/LED_CD", "/LED_OH", "/MCLR", "/OSC1", "/OSC2", "/PGC", "/PGD", "/RX_CMP",
           "/TX_PWM", "/UART_RX", "/UART_TX", "Net-(D1-A)", "Net-(D2-A)", "Net-(Q1-B)", "Net-(D3-A)"}
GROUP_COLORS = {"power": (220, 30, 30), "ground": (40, 40, 40), "digital": (20, 150, 60),
                "analog": (30, 90, 220), "vref": (185, 185, 185)}  # white wire, gray in 2D so it shows on white
WIRE_W = 0.5
# Copper model of a breadboard. Each hole is an undrilled B.Cu pad and each clip a B.Cu track, so a
# jumper lying over an empty hole touches nothing. A jumper end is a via (the leg going into the hole).
WIRE_LAYERS = ("F.Cu", "In1.Cu", "In2.Cu")  # a jumper that crosses another goes on another layer
STRIP_LAYER, STRIP_W = "B.Cu", 1.0
HOLE_PAD = 1.2
VIA_SIZE, VIA_DRILL = 1.0, 0.5
REACH = 1.1  # a wire this close to a breadboard pad or via touches it; the lanes between holes are 1.27 away
CLEARANCE = 0.2  # the Default netclass clearance
WIRES_REF = "W1"  # board-only footprint that carries the 3D model of the wires
MODEL_DIR = "pic_modem.3dshapes"
BOARD_TOP = 0.2  # mm above the PCB surface; parts sit on the PCB, so the breadboard model is a low slab

U = lambda: str(uuid.uuid4())


def group(net):
    if net == "/VREF":
        return "vref"
    if net in POWER:
        return "power"
    if net in GROUND:
        return "ground"
    return "digital" if net in DIGITAL else "analog"


# ---------- s-expression helpers ----------

def block_end(s, i):
    d, q, j = 0, False, i
    while j < len(s):
        c = s[j]
        if q:
            if c == "\\":
                j += 1
            elif c == '"':
                q = False
        elif c == '"':
            q = True
        elif c == "(":
            d += 1
        elif c == ")":
            d -= 1
            if d == 0:
                return j + 1
        j += 1
    raise ValueError("unbalanced")


def top_blocks(s):
    i = s.index("(", 1)
    while True:
        e = block_end(s, i)
        yield i, e
        j = s.find("(", e)
        if j < 0:
            return
        i = j


def rot(x, y, a):
    t = math.radians(a)
    return x * math.cos(t) + y * math.sin(t), -x * math.sin(t) + y * math.cos(t)


# ---------- breadboard footprint ----------

def holes_local():
    for c in range(1, COLS + 1):
        for r in "abcdefghij":
            yield c, r
    for r in RAILS:
        for c in RAIL_COLS:
            yield c, r


def local_xy(c, r):
    return (c - 1) * P, ROW_Y[r]


def pad_name(c, r):
    return f"{r}{c}"


def footprint_graphics():
    g = []
    line = lambda x1, y1, x2, y2, layer, w: g.append(
        f'\t(fp_line (start {x1:.3f} {y1:.3f}) (end {x2:.3f} {y2:.3f}) (stroke (width {w}) (type solid)) (layer "{layer}") (uuid "{U()}"))')
    rect = lambda x1, y1, x2, y2, layer, w: g.append(
        f'\t(fp_rect (start {x1:.3f} {y1:.3f}) (end {x2:.3f} {y2:.3f}) (stroke (width {w}) (type solid)) (fill no) (layer "{layer}") (uuid "{U()}"))')
    text = lambda t, x, y, size: g.append(
        f'\t(fp_text user "{t}" (at {x:.3f} {y:.3f} 0) (layer "F.SilkS") (uuid "{U()}") (effects (font (size {size} {size}) (thickness {size / 7:.3f}))))')
    x1, y1, x2, y2 = BODY
    rect(x1, y1, x2, y2, "F.Fab", 0.25)
    rect(-1.5, 12.0, 62 * P + 1.5, 15.9, "F.Fab", 0.1)
    for c, r in holes_local():  # the holes are B.Cu pads, so mark them on the front too
        x, y = local_xy(c, r)
        g.append(f'\t(fp_circle (center {x:.3f} {y:.3f}) (end {x + 0.45:.3f} {y:.3f}) (stroke (width 0.1) (type solid)) '
                 f'(fill no) (layer "F.Fab") (uuid "{U()}"))')
    xa, xb = (RAIL_COLS[0] - 1) * P - 1.5, (RAIL_COLS[-1] - 1) * P + 1.5
    for rail, dy in (("T+", -1.8), ("T-", 1.8), ("B-", -1.8), ("B+", 1.8)):
        y = RAILS[rail] + dy
        line(xa, y, xb, y, "F.SilkS", 0.15)
        text(rail[1], xa - 1.6, RAILS[rail], 1.2)
        text(rail[1], xb + 1.6, RAILS[rail], 1.2)
    for c in (1, 5, 10, 15, 20, 25, 30, 35, 40, 45, 50, 55, 60):
        x = (c - 1) * P
        text(str(c), x, -2.3, 0.8)
        text(str(c), x, 30.3, 0.8)
    for r in "abcdefghij":
        text(r, -2.4, ROW_Y[r], 0.8)
        text(r, 62 * P + 2.4, ROW_Y[r], 0.8)
    return g


def footprint_pads(net_of=lambda c, r: None):
    """One B.Cu pad per breadboard hole; net_of gives (code, name) of the strip it belongs to."""
    out = []
    for c, r in holes_local():
        x, y = local_xy(c, r)
        net = net_of(c, r)
        out.append(f'\t(pad "{pad_name(c, r)}" smd circle (at {x:.3f} {y:.3f}) (size {HOLE_PAD} {HOLE_PAD}) '
                   f'(layers "B.Cu" "B.Mask")'
                   + (f' (net {net[0]} "{net[1]}")' if net else "") + f' (uuid "{U()}"))')
    return out


def footprint_text(ref="BB**", value="Breadboard_830", at=None, net_of=lambda c, r: None):
    head = [f'(footprint "{FP_NAME.split(":")[1] if at is None else FP_NAME}"']
    if at is None:
        head += ["\t(version 20241229)", '\t(generator "breadboard.py")']
    head += ['\t(layer "F.Cu")', f'\t(uuid "{U()}")'] if at is not None else ['\t(layer "F.Cu")']
    if at is not None:
        head.append(f"\t(at {at[0]:.4f} {at[1]:.4f})")
    head += ['\t(descr "Full-size 830-point solderless breadboard. Origin is hole a1; holes and clips are B.Cu copper")',
             f'\t(property "Reference" "{ref}" (at -6.5 27.94 90) (layer "F.SilkS") (uuid "{U()}") (effects (font (size 2 2) (thickness 0.3)) (justify left)))',
             f'\t(property "Value" "{value}" (at -6.5 19 90) (layer "F.SilkS") (uuid "{U()}") (effects (font (size 2 2) (thickness 0.3)) (justify left)))',
             "\t(attr board_only exclude_from_pos_files exclude_from_bom)"]
    model = [f'\t(model "${{KIPRJMOD}}/{MODEL_DIR}/Breadboard_830.wrl")']
    return "\n".join(head + footprint_graphics() + footprint_pads(net_of) + model + [")"])


# ---------- 3D models (VRML, 1 unit = 2.54 mm, y up) ----------

def vrml(boxes):
    """boxes: (x1, y1, x2, y2, z1, z2, (r, g, b)) or (corners, z1, z2, (r, g, b)) in PCB millimetres."""
    by_color = {}
    for *box, color in boxes:
        if len(box) == 6:
            x1, y1, x2, y2, z1, z2 = box
            box = [((x1, y1), (x2, y1), (x2, y2), (x1, y2)), z1, z2]
        by_color.setdefault(color, []).append(box)
    out = ["#VRML V2.0 utf8"]
    # counter-clockwise seen from outside once y is flipped, so the normals point out
    faces = [(0, 1, 2, 3), (4, 7, 6, 5), (0, 4, 5, 1), (1, 5, 6, 2), (2, 6, 7, 3), (3, 7, 4, 0)]
    for (r, g, b), items in by_color.items():
        pts, idx = [], []
        for corners, z1, z2 in items:
            if sum(x * v - u * y for (x, y), (u, v) in zip(corners, corners[1:] + corners[:1])) < 0:
                corners = corners[::-1]  # same turning sense as an axis-aligned box, so the faces point out
            n = len(pts)
            pts += [(x / P, -y / P, z / P) for z in (z1, z2) for x, y in corners]
            idx += [f"{n + a},{n + b_},{n + c},{n + d},-1" for a, b_, c, d in faces]
        out.append(f"Shape {{ appearance Appearance {{ material Material {{ diffuseColor {r / 255:.3f} {g / 255:.3f} {b / 255:.3f} }} }}\n"
                   f"  geometry IndexedFaceSet {{ coord Coordinate {{ point [ "
                   + ", ".join(f"{x:.4f} {y:.4f} {z:.4f}" for x, y, z in pts) + " ] }\n  coordIndex [ " + ", ".join(idx) + " ] } }")
    return "\n".join(out) + "\n"


def breadboard_wrl():
    top = BOARD_TOP
    x1, y1, x2, y2 = BODY
    boxes = [(x1, y1, x2, y2, 0, top, (235, 235, 230)),
             (-1.5, 12.6, 62 * P + 1.5, 15.3, top, top + 0.01, (190, 190, 185))]
    for c, r in holes_local():
        x, y = local_xy(c, r)
        boxes.append((x - 0.5, y - 0.5, x + 0.5, y + 0.5, top, top + 0.01, (40, 40, 40)))
    xa, xb = (RAIL_COLS[0] - 1) * P - 1.5, (RAIL_COLS[-1] - 1) * P + 1.5
    red, blue = (220, 30, 30), (25, 90, 230)  # the stripes printed on a real breadboard
    for rail, dy, color in (("T+", -1.8, red), ("T-", 1.8, blue), ("B-", -1.8, blue), ("B+", 1.8, red)):
        y = RAILS[rail] + dy
        boxes.append((xa, y - 0.2, xb, y + 0.2, top, top + 0.01, color))
    return vrml(boxes)


def jumpers_wrl(jumpers):
    """Flat solid-core jumpers lying on the breadboards, in their 2D colours."""
    boxes = []
    for net, _, _, path, layer in jumpers:
        z = BOARD_TOP + WIRE_W * WIRE_LAYERS.index(layer)  # an inner-layer wire lies over the wires it crosses
        looks = [(WIRE_W / 2, WIRE_W, GROUP_COLORS[group(net)])]
        if group(net) == "vref":  # true white with a dark rim, or it vanishes on the white breadboard
            looks = [(WIRE_W / 2, WIRE_W, (245, 245, 245)), (WIRE_W / 2 + 0.15, WIRE_W * 0.8, GROUP_COLORS["ground"])]
        for (xa, ya), (xb, yb) in zip(path, path[1:]):
            L = math.hypot(xb - xa, yb - ya) or 1
            for h, height, color in looks:
                dx, dy = (xb - xa) / L * h, (yb - ya) / L * h  # half a wire width along the wire
                nx, ny = -dy, dx
                corners = ((xa - dx + nx, ya - dy + ny), (xb + dx + nx, yb + dy + ny),
                           (xb + dx - nx, yb + dy - ny), (xa - dx - nx, ya - dy - ny))
                boxes.append((corners, z, z + height, color))
    return vrml(boxes)


def box_wrl(fp, height, color):
    xs, ys = [x for x, _ in fp["crt"]], [y for _, y in fp["crt"]]
    return vrml([(min(xs) + 0.5, min(ys) + 0.5, max(xs) - 0.5, max(ys) - 0.5, 0, height, color)])


def set_model(b, path):
    """Replace the footprint's 3D models with one model file."""
    while (i := b.find("(model ")) >= 0:
        b = b[:i].rstrip() + b[block_end(b, i):]
    return b[:b.rstrip().rindex(")")].rstrip() + f'\n\t(model "{path}")\n)'


def wires_footprint(jumpers):
    field = lambda name, value: (f'\t(property "{name}" "{value}" (at 0 0 0) (layer "F.Fab") (hide yes) (uuid "{U()}") '
                                 '(effects (font (size 1 1) (thickness 0.15))))')
    return "\n".join(['(footprint "Jumpers"', '\t(layer "F.Cu")', f'\t(uuid "{U()}")', "\t(at 0 0)",
                      '\t(descr "3D model of the breadboard wires, written by breadboard.py")',
                      field("Reference", WIRES_REF), field("Value", "Jumpers"),
                      "\t(attr board_only exclude_from_pos_files exclude_from_bom)",
                      # iBOM draws only F.Cu and B.Cu tracks, so inner-layer jumpers get a copy on F.Fab
                      *[f'\t(fp_line (start {p[0]:.4f} {p[1]:.4f}) (end {q[0]:.4f} {q[1]:.4f}) '
                        f'(stroke (width {WIRE_W}) (type solid)) (layer "F.Fab") (uuid "{U()}"))'
                        for _, _, _, path, layer in jumpers if layer != "F.Cu" for p, q in zip(path, path[1:])],
                      f'\t(model "${{KIPRJMOD}}/{MODEL_DIR}/jumpers.wrl")', ")"])


# ---------- board geometry ----------

def board_positions(s):
    pos = {}
    for a, e in top_blocks(s):
        b = s[a:e]
        if b.startswith(f'(footprint "{FP_NAME}"'):
            ref = re.search(r'\(property "Reference" "([^"]+)"', b).group(1)
            m = re.search(r'\(at ([\d.\-]+) ([\d.\-]+)', b)
            pos[ref] = (float(m.group(1)), float(m.group(2)))
    return {ref: pos.get(ref, d[2]) for ref, d in BOARDS.items()}


ORIGIN = {}


def hole_xy(h):
    if h[0] == "OFF":
        return h[1], h[2]
    board, col, row = h
    if row in RAILS and col not in RAIL_COLS:
        raise ValueError(f"no rail hole at {board} {col}{row}")
    bx, by = ORIGIN[board]
    return bx + (col - 1) * P, by + ROW_Y[row]


def strip_of(h):
    if h[0] == "OFF":
        return h
    board, col, row = h
    return (board, row) if row in RAILS else (board, col, "top" if row in "abcde" else "bot")


STOCK = "/Applications/KiCad/KiCad.app/Contents/SharedSupport/footprints"
PROJECT_LIB = __import__("os").path.join(__import__("os").path.dirname(__file__), "../pic_modem/pic_modem.pretty")


def lib_footprint(fpid):
    lib, name = fpid.split(":")
    d = PROJECT_LIB if lib == "pic_modem" else f"{STOCK}/{lib}.pretty"
    return open(f"{d}/{name}.kicad_mod").read()


def parse_footprints(s):
    """ref -> pads {pad: (x, y, net)} and courtyard points, in footprint coordinates.

    Positions come from the library; the board only supplies the nets, because
    pad positions on the board are rewritten for bent legs."""
    fps = {}
    for a, e in top_blocks(s):
        b = s[a:e]
        if not b.startswith("(footprint") or b.startswith(f'(footprint "{FP_NAME}"'):
            continue
        m = re.search(r'\(property "Reference" "([^"]+)"', b)
        if not m or m.group(1) == WIRES_REF:
            continue
        nets = {}
        for pm in re.finditer(r'\(pad "([^"]*)"', b):
            nm = re.search(r'\(net \d+ "([^"]*)"\)', b[pm.start():block_end(b, pm.start())])
            nets[pm.group(1)] = nm.group(1) if nm else ""
        lib = lib_footprint(b.split('"')[1])
        pads = {}
        size = {}
        for pm in re.finditer(r'\(pad "([^"]*)" \w+ \w+\s*\(at ([\d.\-]+) ([\d.\-]+)[^)]*\)\s*\(size ([\d.]+) ([\d.]+)', lib):
            if pm.group(1):
                pads[pm.group(1)] = (float(pm.group(2)), float(pm.group(3)), nets.get(pm.group(1), ""))
                size[pm.group(1)] = max(float(pm.group(4)), float(pm.group(5)))
        npth = [(float(x), float(y), float(d) / 2) for x, y, d in
                re.findall(r'\(pad "" np_thru_hole \w+\s*\(at ([\d.\-]+) ([\d.\-]+)[^)]*\)\s*\(size ([\d.]+)', lib)]
        crt = []
        for cm in re.finditer(r'\(fp_(line|rect|circle|poly)', lib):
            cb = lib[cm.start():block_end(lib, cm.start())]
            if '(layer "F.CrtYd")' not in cb:
                continue
            xy = [(float(x), float(y)) for x, y in re.findall(r'\((?:start|end|center|xy) ([\d.\-]+) ([\d.\-]+)\)', cb)]
            if cm.group(1) == "circle":
                (cx, cy), (ex, ey) = xy
                r = math.dist((cx, cy), (ex, ey))
                xy = [(cx - r, cy - r), (cx + r, cy + r)]
            crt += xy
        fps[m.group(1)] = dict(pads=pads, size=size, crt=crt, npth=npth)
    return fps


def existing_wires(s, codes):
    """Jumpers already on the board: (net, start point, end point, path, layer), one per chain of segments."""
    names = {c: n for n, c in codes.items()}
    chains = {}
    for x1, y1, x2, y2, layer, code in re.findall(
            r'\(segment \(start ([\d.\-]+) ([\d.\-]+)\) \(end ([\d.\-]+) ([\d.\-]+)\) \(width [\d.]+\) '
            r'\(layer "(F.Cu|In1.Cu|In2.Cu)"\) \(net (\d+)\)', s):
        key = (names.get(int(code), ""), layer)
        p, q = (round(float(x1), 3), round(float(y1), 3)), (round(float(x2), 3), round(float(y2), 3))
        chains.setdefault(key, []).append((p, q))
    wires = []
    for (net, layer), segs in chains.items():
        adj = {}
        for p, q in segs:
            adj.setdefault(p, []).append(q)
            adj.setdefault(q, []).append(p)
        seen = set()
        for start in [p for p, n in adj.items() if len(n) == 1]:
            if start in seen:
                continue
            path, prev = [start], None
            while True:
                nxt = [q for q in adj[path[-1]] if q != prev]
                if len(nxt) != 1:
                    break
                prev = path[-1]
                path.append(nxt[0])
            seen |= {path[0], path[-1]}
            if len(adj[path[-1]]) == 1:  # a plain chain; a branched one is dropped and rerouted
                wires.append((net, path[0], path[-1], path, layer))
    return wires


def part_origin(ref):
    if ref in PLACE:
        board, col, row, a, _ = PLACE[ref]
        return hole_xy((board, col, row)), a
    board, dx, dy, a = OFFBOARD[ref]
    bx, by = ORIGIN[board]
    return (bx + dx, by + dy), a


def part_boxes(fps):
    boxes = {}
    for ref in list(PLACE) + list(OFFBOARD):
        pts = fps[ref]["crt"]
        if not pts:
            continue
        (x0, y0), a = part_origin(ref)
        q = [rot(x, y, a) for x, y in pts]
        boxes[ref] = ((PLACE.get(ref) or OFFBOARD[ref])[0], x0 + min(p[0] for p in q), y0 + min(p[1] for p in q),
                      x0 + max(p[0] for p in q), y0 + max(p[1] for p in q))
    return boxes


# ---------- placement, wiring, checking ----------

def layout(fps, old=()):
    """Place the parts, keep the old jumpers that still join their net, and route the rest."""
    problems, occupied, pad_hole = [], {}, {}
    for ref, (board, col, row, a, bent) in PLACE.items():
        (x0, y0), _ = part_origin(ref)
        for pad, (lx, ly, net) in fps[ref]["pads"].items():
            if pad in bent:
                h = (board, *bent[pad])
            else:
                dx, dy = rot(lx, ly, a)
                x, y = x0 + dx, y0 + dy
                h = min(((board, c, r) for c, r in holes_local()), key=lambda k: math.dist((x, y), hole_xy(k)))
                if math.dist((x, y), hole_xy(h)) > 0.6:
                    problems.append(f"{ref}.{pad} misses every hole")
                    continue
            if h in occupied:
                problems.append(f"{ref}.{pad} and {occupied[h]} share hole {h}")
            occupied[h] = f"{ref}.{pad}"
            pad_hole[(ref, pad)] = h
    blocked = []  # off-board mounting holes, which no wire may cross
    for ref in OFFBOARD:
        (x0, y0), a = part_origin(ref)
        for pad, (lx, ly, net) in fps[ref]["pads"].items():
            dx, dy = rot(lx, ly, a)
            pad_hole[(ref, pad)] = ("OFF", round(x0 + dx, 4), round(y0 + dy, 4))
        for lx, ly, radius in fps[ref]["npth"]:
            dx, dy = rot(lx, ly, a)
            blocked.append((x0 + dx, y0 + dy, radius))
    strip_net = {}
    for (ref, pad), h in pad_hole.items():
        net = fps[ref]["pads"][pad][2]
        st = strip_of(h)
        if st in strip_net and strip_net[st] != net:
            problems.append(f"short in {st}: {strip_net[st]} and {net} ({ref}.{pad})")
        strip_net.setdefault(st, net)
    for board, (_, rails, _) in BOARDS.items():
        for r, net in rails.items():
            if (board, r) in strip_net and strip_net[(board, r)] != net:
                problems.append(f"rail {board} {r} is {net} but {strip_net[(board, r)]} is plugged in")
            strip_net[(board, r)] = net
    boxes = part_boxes(fps)

    def under(h):
        x, y = hole_xy(h)
        # courtyards carry 0.25-0.5 mm of margin; a jumper fits beside the real body
        m = 0.3
        return any(b[0] == h[0] and b[1] + m < x < b[3] - m and b[2] + m < y < b[4] - m for b in boxes.values())

    free = {}
    for board in BOARDS:
        for c, r in holes_local():
            h = (board, c, r)
            if h not in occupied and not under(h):
                free.setdefault(strip_of(h), []).append(h)
    for (ref, pad), h in pad_hole.items():
        if h[0] == "OFF":
            free[h] = [h]
    by_net = {}
    for st, net in strip_net.items():
        if net and not net.startswith("unconnected-"):
            by_net.setdefault(net, []).append(st)
    manhattan = lambda p, q: abs(p[0] - q[0]) + abs(p[1] - q[1])
    ctx = route_context(occupied, boxes, [h for h in pad_hole.values() if h[0] == "OFF"], blocked)
    ctx["reach"] = {h: fps[ref]["size"][pad] / 2 + WIRE_W / 2 + CLEARANCE for (ref, pad), h in pad_hole.items()}

    def open_holes(st):
        """Free holes of a strip that no routed wire lies over, so a via there shorts nothing."""
        return [h for h in free.get(st, []) if h[0] == "OFF" or not covered(hole_xy(h), ctx)]
    jumpers = []
    where = {tuple(round(v, 3) for v in hole_xy(h)): h for st in free for h in free[st]}
    for net, pa, pb, path, layer in old:
        ha, hb = where.get(pa), where.get(pb)
        if ha and hb and strip_net.get(strip_of(ha)) == net == strip_net.get(strip_of(hb)) and strip_of(ha) != strip_of(hb):
            free[strip_of(ha)].remove(ha)
            free[strip_of(hb)].remove(hb)
            del where[pa], where[pb]
            ctx["used"] += [(p, q, layer, net) for p, q in zip(path, path[1:])]
            ctx["ends"] |= {ha, hb}
            jumpers.append((net, ha, hb, path, layer))
    for net, strips in sorted(by_net.items()):
        # Kruskal over the strips of one net, each edge priced by its best routed wire
        edges = []
        for i, a in enumerate(strips):
            for b in strips[i + 1:]:
                if a[0] == b[0] == "OFF":  # Dupont leads go to the board, not pin to pin
                    continue
                pairs = sorted(((manhattan(hole_xy(ha), hole_xy(hb)), ha, hb)
                                for ha in open_holes(a) for hb in open_holes(b)), key=lambda t: t[0])[:6]
                if pairs:
                    c, path, layer, ha, hb = min((route(hole_xy(ha), hole_xy(hb), ctx, {a, b}, net) + (ha, hb)
                                                  for _, ha, hb in pairs), key=lambda t: t[0])
                    edges.append((c, a, b))
        root = {st: st for st in strips}

        def find(x):
            while root[x] != x:
                x = root[x]
            return x

        for n, ha, hb, _, _ in jumpers:  # kept wires already join their strips
            if n == net:
                root[find(strip_of(ha))] = find(strip_of(hb))

        tree, room = [], {st: len(free.get(st, [])) for st in strips}
        for c, a, b in sorted(edges, key=lambda e: e[0]):
            if find(a) != find(b) and room[a] and room[b]:
                root[find(a)] = find(b)
                room[a] -= 1
                room[b] -= 1
                tree.append((a, b))
        if len({find(st) for st in strips}) > 1:
            problems.append(f"{net}: no free hole left to join {sorted(strips, key=str)}")
        # the most constrained connection first: an off-board pin has a single hole, a strip has up to five
        for a, b in sorted(tree, key=lambda e: min(len(open_holes(e[0])), len(open_holes(e[1])))):
            pairs = sorted(((manhattan(hole_xy(ha), hole_xy(hb)), ha, hb)
                            for ha in open_holes(a) for hb in open_holes(b)), key=lambda t: t[0])[:10]
            if not pairs:
                problems.append(f"{net}: ran out of holes joining {a} and {b}")
                continue
            _, path, layer, ha, hb = min((route(hole_xy(ha), hole_xy(hb), ctx, {a, b}, net) + (ha, hb)
                                          for _, ha, hb in pairs), key=lambda t: t[0])
            ctx["used"] += [(p, q, layer, net) for p, q in zip(path, path[1:])]
            ctx["ends"] |= {ha, hb}
            free[a].remove(ha)
            free[b].remove(hb)
            jumpers.append((net, ha, hb, path, layer))
    problems += wire_lint(jumpers, ctx)
    return pad_hole, strip_net, jumpers, problems


def courtyard_overlaps(fps):
    boxes = part_boxes(fps)
    out, refs = [], sorted(boxes)
    for i, r1 in enumerate(refs):
        for r2 in refs[i + 1:]:
            b1, b2 = boxes[r1], boxes[r2]
            if b1[0] == b2[0] and b1[1] < b2[3] - TOL and b2[1] < b1[3] - TOL and b1[2] < b2[4] - TOL and b2[2] < b1[4] - TOL:
                if f"{r1}/{r2}" not in ALLOWED_OVERLAPS:
                    out.append(f"{r1}/{r2}")
    return out


def route_context(occupied, boxes, offboard, blocked):
    """Everything a wire should avoid, plus the free lanes between and beside the boards.

    occupied: breadboard holes with a part pin in them; offboard: the off-board pins;
    ends: holes a routed jumper ends in; blocked: mounting holes (x, y, radius)."""
    m = 0.3
    ys = sorted(ORIGIN[bd][1] for bd in BOARDS)
    # five lanes per gap between two boards, 1.2 mm apart
    gaps = [[(y1 + BODY[3] + y2 + BODY[1]) / 2 + 1.2 * k for k in (-2, -1, 0, 1, 2)] for y1, y2 in zip(ys, ys[1:])]
    right = max(ORIGIN[bd][0] for bd in BOARDS) + BODY[2]
    return dict(
        occupied=occupied, offboard=offboard, ends=set(), blocked=blocked,
        outer=[ys[0] + BODY[1] - 7 + 1.2 * k for k in range(3)] + [ys[-1] + BODY[3] + 5 + 1.2 * k for k in range(3)],
        bodies=[(b[1] + m, b[2] + m, b[3] - m, b[4] - m) for b in boxes.values()] + [r[3] for r in regions()],
        gaps=gaps, bus=[right + 3 + 1.5 * i for i in range(8)], used=[])


def covered(pt, ctx):
    """True if a routed wire passes within REACH of this point."""
    x, y = pt
    return any(min(p[0], q[0]) - REACH < x < max(p[0], q[0]) + REACH and min(p[1], q[1]) - REACH < y < max(p[1], q[1]) + REACH
               for p, q, _, _ in ctx["used"])


def holes_near(x1, y1, x2, y2, ctx):
    """Holes and pins whose copper a wire inside this box touches: (hole, has a pin or via)."""
    w = 2.5  # wider than any pin's reach; each hole is then tested with its own
    lo_x, hi_x, lo_y, hi_y = x1 - w, x2 + w, y1 - w, y2 + w

    def touches(h, x, y):
        r = ctx["reach"].get(h, REACH)
        return x1 - r < x < x2 + r and y1 - r < y < y2 + r
    for bd in BOARDS:
        bx, by = ORIGIN[bd]
        if hi_x < bx + BODY[0] or lo_x > bx + BODY[2] or hi_y < by + BODY[1] or lo_y > by + BODY[3]:
            continue
        cols = range(max(1, math.ceil((lo_x - bx) / P) + 1), min(COLS, math.floor((hi_x - bx) / P) + 1) + 1)
        for r, ry in ROW_Y.items():
            if lo_y < by + ry < hi_y:
                for c in cols:
                    if r not in RAILS or c in RAIL_COLS:
                        h = (bd, c, r)
                        if touches(h, bx + (c - 1) * P, by + ry):
                            yield h, h in ctx["occupied"] or h in ctx["ends"]
    for h in ctx["offboard"]:
        if touches(h, h[1], h[2]):
            yield h, True


def board_of_y(x, y):
    """The board under a point, or None for an off-board pin."""
    for bd in BOARDS:
        bx, by = ORIGIN[bd]
        if bx + BODY[0] <= x <= bx + BODY[2] and by + BODY[1] <= y <= by + BODY[3]:
            return bd
    return None


def route(a, b, ctx, own, net):
    """Cheapest flat right-angle path for one solid-core wire: (cost, points, copper layer).

    own: the strips the wire ends in. Its copper may cross their holes but no other hole."""
    (xa, ya), (xb, yb) = a, b
    h = P / 2
    cands = [[a, (xb, ya), b], [a, (xa, yb), b]]
    if abs(xa - xb) < 0.01 or abs(ya - yb) < 0.01:
        cands.append([a, b])
    steps = [k * h for k in (-9, -7, -5, -3, -1, 1, 3, 5, 7, 9)]
    for yl in {*(ya + d for d in steps), *(yb + d for d in steps), *(y for g in ctx["gaps"] for y in g)}:
        cands.append([a, (xa, yl), (xb, yl), b])
    for xl in {*(xa + d for d in steps), *(xb + d for d in steps), *ctx["bus"]}:
        cands.append([a, (xl, ya), (xl, yb), b])
    # between boards that are not neighbours: down to a gap, along the bus, into the other gap
    ba, bb = board_of_y(xa, ya), board_of_y(xb, yb)
    ia, ib = (sorted(BOARDS).index(ba) if ba else None), (sorted(BOARDS).index(bb) if bb else None)
    if ia is not None and ib is not None and abs(ia - ib) >= 2:
        ga = ctx["gaps"][ia if ib > ia else ia - 1]
        gb = ctx["gaps"][ib - 1 if ib > ia else ib]
        for xl in ctx["bus"]:
            for y1 in ga:
                cands.append([a, (xa, y1), (xl, y1), (xl, yb), b])
                for y2 in gb:
                    cands.append([a, (xa, y1), (xl, y1), (xl, y2), (xb, y2), b])
            for y2 in gb:
                cands.append([a, (xl, ya), (xl, y2), (xb, y2), b])
    if ba is None or bb is None:  # an off-board pin: step aside, run along a gap between boards, then in
        lanes = [y for g in ctx["gaps"] for y in g] + ctx["outer"]
        for d in steps:
            for g in lanes:
                cands += [[a, (xa + d, ya), (xa + d, g), (xb, g), b], [a, (xa, g), (xb + d, g), (xb + d, yb), b]]
    ends = {ba, bb}
    others = [(ORIGIN[bd][0] + BODY[0], ORIGIN[bd][1] + BODY[1], ORIGIN[bd][0] + BODY[2], ORIGIN[bd][1] + BODY[3])
              for bd in BOARDS if bd not in ends]

    def cost(path):
        """Layer-independent cost, and the different-net wires it would cross per layer."""
        c, clash = 0.0, {layer: 0 for layer in WIRE_LAYERS}
        for (x1, y1), (x2, y2) in zip(path, path[1:]):
            for bx1, by1, bx2, by2 in others:  # a wire never lies across a board it does not serve
                if min(x1, x2) < bx2 and max(x1, x2) > bx1 and min(y1, y2) < by2 and max(y1, y2) > by1:
                    c += 300
        for (x1, y1), (x2, y2) in zip(path, path[1:]):
            c += abs(x1 - x2) + abs(y1 - y2) + 2
            lo_x, hi_x, lo_y, hi_y = min(x1, x2), max(x1, x2), min(y1, y2), max(y1, y2)
            for hx, hy, radius in ctx["blocked"]:
                m = radius + WIRE_W / 2 + 0.3
                if lo_x - m < hx < hi_x + m and lo_y - m < hy < hi_y + m:
                    c += 1000
            for hole, pin in holes_near(lo_x, lo_y, hi_x, hi_y, ctx):
                if pin:
                    c += 8 if strip_of(hole) in own else 1000
                else:
                    c += 0.6
            for bx1, by1, bx2, by2 in ctx["bodies"]:
                ix = min(hi_x, bx2) - max(lo_x, bx1)
                iy = min(hi_y, by2) - max(lo_y, by1)
                inside = lambda q: bx1 < q[0] < bx2 and by1 < q[1] < by2
                if ix >= 0 and iy >= 0 and not inside(a) and not inside(b):  # only an off-board pin starts in a body
                    c += 200 + 10 * max(ix, iy)
            for (u1, v1), (u2, v2), layer, other in ctx["used"]:
                if abs(y1 - y2) < 0.01 and abs(v1 - v2) < 0.01 and abs(y1 - v1) < 0.5:
                    c += 20 * max(0, min(hi_x, max(u1, u2)) - max(lo_x, min(u1, u2)))
                elif abs(x1 - x2) < 0.01 and abs(u1 - u2) < 0.01 and abs(x1 - u1) < 0.5:
                    c += 20 * max(0, min(hi_y, max(v1, v2)) - max(lo_y, min(v1, v2)))
                elif (abs(y1 - y2) < 0.01) != (abs(v1 - v2) < 0.01):
                    hx, hy = ((x1, x2), y1) if abs(y1 - y2) < 0.01 else ((u1, u2), v1)
                    vx, vy = (u1, (v1, v2)) if abs(y1 - y2) < 0.01 else (x1, (y1, y2))
                    e = WIRE_W  # a corner resting on the other wire touches it too
                    if min(hx) - e < vx < max(hx) + e and min(vy) - e < hy < max(vy) + e:
                        c += 1.5
                        if other != net:
                            clash[layer] += 1
        return c, clash

    best = (math.inf, None, None)
    for path in cands:
        c, clash = cost(path)
        for i, layer in enumerate(WIRE_LAYERS):  # crossing a wire on the same layer would short it
            best = min(best, (c + 1000 * clash[layer] + 0.5 * i, path, layer), key=lambda t: t[0])
    return best


def wire_lint(jumpers, ctx):
    """Wires over part bodies, and wires of different nets stacked on each other. DRC checks the copper."""
    out = []
    segs = [(net, p, q) for net, _, _, path, _ in jumpers for p, q in zip(path, path[1:])]
    for net, ha, hb, path, _ in jumpers:
        a, b = path[0], path[-1]
        for (x1, y1), (x2, y2) in zip(path, path[1:]):
            for bx1, by1, bx2, by2 in ctx["bodies"]:
                inside = lambda q: bx1 < q[0] < bx2 and by1 < q[1] < by2
                if min(x1, x2) < bx2 and max(x1, x2) > bx1 and min(y1, y2) < by2 and max(y1, y2) > by1 \
                        and not inside(a) and not inside(b):
                    out.append(f"{net} wire crosses a part body near ({x1:.1f}, {y1:.1f})")
    for i, (n1, (x1, y1), (x2, y2)) in enumerate(segs):
        for n2, (u1, v1), (u2, v2) in segs[i + 1:]:
            if n1 == n2:
                continue
            if abs(y1 - y2) < .01 and abs(v1 - v2) < .01 and abs(y1 - v1) < .3 and \
                    min(max(x1, x2), max(u1, u2)) - max(min(x1, x2), min(u1, u2)) > .3:
                out.append(f"{n1} and {n2} overlap at y={y1:.1f}")
            if abs(x1 - x2) < .01 and abs(u1 - u2) < .01 and abs(x1 - u1) < .3 and \
                    min(max(y1, y2), max(v1, v2)) - max(min(y1, y2), min(v1, v2)) > .3:
                out.append(f"{n1} and {n2} overlap at x={x1:.1f}")
    return out


def regions():
    """Per region: the bracket polyline, the label anchor, and the box the label text covers."""
    for bd, c1, c2, side, label in REGIONS:
        bx, by = ORIGIN[bd]
        x1, x2 = bx + (c1 - 1) * P - 1.2, bx + (c2 - 1) * P + 1.2
        y = by + (BODY[1] - 1.2 if side == "top" else BODY[3] + 1.2)
        tick = 0.8 if side == "top" else -0.8
        ty = y - 1.4 if side == "top" else y + 1.4
        half = 0.7 * len(label)  # 1.6 mm KiCad font, about 1.4 mm per character
        xm = (x1 + x2) / 2
        yield [(x1, y + tick), (x1, y), (x2, y), (x2, y + tick)], label, (xm, ty), (xm - half, ty - 1.1, xm + half, ty + 1.1)


def annotations():
    """Region brackets with labels."""
    out = []
    for poly, label, (tx, ty), _ in regions():
        for (u1, v1), (u2, v2) in zip(poly, poly[1:]):
            out.append(f'(gr_line (start {u1:.3f} {v1:.3f}) (end {u2:.3f} {v2:.3f}) (stroke (width 0.25) (type solid)) (layer "{LABEL_LAYER}") (uuid "{U()}"))')
        out.append(f'(gr_text "{label}" (at {tx:.3f} {ty:.3f} 0) (layer "{LABEL_LAYER}") (uuid "{U()}") (effects (font (size 1.6 1.6) (thickness 0.25))))')
    return out


def outline(boxes):
    xs = [ORIGIN[bd][0] + BODY[0] for bd in BOARDS] + [ORIGIN[bd][0] + BODY[2] for bd in BOARDS] + \
         [b[1] for b in boxes.values()] + [b[3] for b in boxes.values()]
    ys = [ORIGIN[bd][1] + BODY[1] for bd in BOARDS] + [ORIGIN[bd][1] + BODY[3] for bd in BOARDS] + \
         [b[2] for b in boxes.values()] + [b[4] for b in boxes.values()]
    x1, y1, x2, y2 = min(xs) - 8, min(ys) - 12, max(xs) + 8, max(ys) + 8
    return [f'(gr_rect (start {x1:.3f} {y1:.3f}) (end {x2:.3f} {y2:.3f}) (stroke (width 0.1) (type solid)) (fill no) (layer "Edge.Cuts") (uuid "{U()}"))']


def segment(p, q, width, layer, code):
    return (f'(segment (start {p[0]:.4f} {p[1]:.4f}) (end {q[0]:.4f} {q[1]:.4f}) (width {width}) '
            f'(layer "{layer}") (net {code}) (uuid "{U()}"))')


def copper(jumpers, strip_net, codes):
    """Jumper wires with a via at each breadboard end, and one B.Cu clip per breadboard strip."""
    out = [segment(p, q, WIRE_W, layer, codes[net]) for net, _, _, path, layer in jumpers for p, q in zip(path, path[1:])]
    for net, ha, hb, _, _ in jumpers:
        for h in (ha, hb):
            if h[0] != "OFF":
                x, y = hole_xy(h)
                out.append(f'(via (at {x:.4f} {y:.4f}) (size {VIA_SIZE}) (drill {VIA_DRILL}) (layers "F.Cu" "B.Cu") '
                           f'(net {codes[net]}) (uuid "{U()}"))')
    for bd in BOARDS:
        ends = {}
        for c, r in holes_local():
            ends.setdefault(strip_of((bd, c, r)), []).append(hole_xy((bd, c, r)))
        for st, pts in ends.items():
            out.append(segment(min(pts), max(pts), STRIP_W, STRIP_LAYER, codes.get(strip_net.get(st, ""), 0)))
    return out


def place_footprint(b, ref, pad_hole, fps):
    (x0, y0), a = part_origin(ref)
    bent = PLACE[ref][4] if ref in PLACE else {}
    b = re.sub(r'^(\(footprint "[^"]+"\s*\(layer "[^"]+"\)\s*\(uuid "[^"]+"\)\s*)\(at [^)]*\)',
               lambda m: m.group(1) + f"(at {x0:.4f} {y0:.4f}{' ' + str(a) if a else ''})", b, count=1)

    def pad_fix(m):
        pad, kind = m.group(1), m.group(2)
        lx, ly, _ = fps[ref]["pads"][pad]
        if pad in bent:
            hx, hy = hole_xy(pad_hole[(ref, pad)])
            lx, ly = rot(hx - x0, hy - y0, -a)
        return f'(pad "{pad}" {kind} (at {lx:.4f} {ly:.4f}{" " + str(a) if a else ""})'

    return re.sub(r'\(pad "([^"]+)" (\w+ \w+)\s*\(at ([\d.\-]+) ([\d.\-]+)(?: [\d.\-]+)?\)', pad_fix, b)


# DRC checks that mean nothing on a breadboard; the script checks courtyards itself with TOL and ALLOWED_OVERLAPS
IGNORED_DRC = ["solder_mask_bridge", "silk_overlap", "silk_over_copper", "courtyards_overlap",
               "lib_footprint_mismatch", "lib_footprint_issues"]
KICAD_CLI = "/Applications/KiCad/KiCad.app/Contents/MacOS/kicad-cli"
KICAD_PYTHON = "/Applications/KiCad/KiCad.app/Contents/Frameworks/Python.framework/Versions/Current/bin/python3"
IBOM = os.path.expanduser("~/Documents/KiCad/9.0/3rdparty/plugins/org_openscopeproject_InteractiveHtmlBom/"
                          "generate_interactive_bom.py")
# Runs in the iBOM page after its own onload: iBOM draws only F.Cu and B.Cu tracks, so the inner-layer
# jumpers become front tracks (and their F.Fab copies go), and each net gets its group color. The group
# color wins over a color saved in the browser, which every iBOM page of this board shares.
IBOM_JS = """<script>
window.addEventListener("load", function () {
  var inner = %s, colors = %s, drop = {};
  var key = function (a, b) { return [a[0], a[1], b[0], b[1]].map(function (v) { return v.toFixed(2); }).join(); };
  inner.forEach(function (t) {
    pcbdata.tracks.F.push({start: [t[0], t[1]], end: [t[2], t[3]], width: %s, net: t[4]});
    drop[key([t[0], t[1]], [t[2], t[3]])] = 1;
  });
  pcbdata.drawings.fabrication.F = pcbdata.drawings.fabrication.F.filter(function (d) {
    return !(d.type === "segment" && drop[key(d.start, d.end)]);
  });
  settings.netColors = Object.assign(settings.netColors, colors);
  resizeAll();
  populateBomTable();
});
</script>
"""


def write_project(pro, nets):
    """Netclasses that colour the jumpers by signal group, and the DRC severities for a breadboard."""
    d = json.load(open(pro))
    base = next(c for c in d["net_settings"]["classes"] if c["name"] == "Default")
    base.update(track_width=WIRE_W, via_diameter=VIA_SIZE, via_drill=VIA_DRILL)
    classes = [base]
    for i, (name, (r, g, b)) in enumerate(GROUP_COLORS.items()):
        classes.append(dict(base, name=name.capitalize(), priority=i, pcb_color=f"rgba({r}, {g}, {b}, 1.000)"))
    d["net_settings"]["classes"] = classes
    d["net_settings"]["netclass_patterns"] = [{"netclass": group(n).capitalize(), "pattern": n}
                                              for n in sorted(nets) if n and not n.startswith("unconnected-")]
    d["board"]["design_settings"]["rule_severities"].update({k: "ignore" for k in IGNORED_DRC})
    json.dump(d, open(pro, "w"), indent=2)
    open(pro, "a").write("\n")


def drc(pcb):
    """KiCad DRC on the written board: every violation and unconnected item, as text."""
    out = pcb + ".drc.json"
    __import__("subprocess").run([KICAD_CLI, "pcb", "drc", "--format", "json", "-o", out, pcb], capture_output=True, check=True)
    d = json.load(open(out))
    os.remove(out)
    return [f"DRC {v['type']}: " + " | ".join(i["description"] for i in v["items"])
            for v in d["violations"] + d["unconnected_items"] if v.get("severity", "error") != "ignore"]


def ensure_layers(s):
    """Four copper layers: jumpers on F.Cu and In1.Cu, breadboard holes and clips on B.Cu."""
    if '"In1.Cu"' not in s:
        # KiCad lists copper layers in stack order: F.Cu, In1.Cu, In2.Cu, B.Cu
        s = s.replace('\t\t(2 "B.Cu" signal)', '\t\t(4 "In1.Cu" signal)\n\t\t(6 "In2.Cu" signal)\n\t\t(2 "B.Cu" signal)', 1)
    s = re.sub(r'\n\t\t\((47|49|51|53|55) "User\.[5-9]" user\)', "", s)
    return re.sub(r'\(paper "[^"]+"\)', '(paper "A2")', s, count=1)


def do_layout(src, dst, reroute=False):
    s = ensure_layers(open(src).read())
    ORIGIN.update(board_positions(s))
    fps = parse_footprints(s)
    missing = (set(PLACE) | set(OFFBOARD)) - set(fps)
    assert not missing, missing
    codes = {name: int(n) for n, name in re.findall(r'^\t\(net (\d+) "([^"]*)"\)', s, re.M)}
    old = [] if reroute else existing_wires(s, codes)
    pad_hole, strip_net, jumpers, problems = layout(fps, old)
    keep, parked, placed = [], 0, set()
    for a, e in top_blocks(s):
        b = s[a:e]
        if b.startswith(("(gr_", "(segment", "(via", "(arc", "(zone", f'(footprint "{FP_NAME}"')):
            continue
        if b.startswith("(footprint"):
            ref = re.search(r'\(property "Reference" "([^"]+)"', b).group(1)
            if ref == WIRES_REF:
                continue
            if ref in PLACE or ref in OFFBOARD:
                b = place_footprint(b, ref, pad_hole, fps)
                placed.add(ref)
            else:
                b = re.sub(r'^(\(footprint "[^"]+"\s*\(layer "[^"]+"\)\s*\(uuid "[^"]+"\)\s*)\(at [^)]*\)',
                           lambda m: m.group(1) + f"(at {40 + 28 * (parked % 18)} {300 + 22 * (parked // 18)})", b, count=1)
                parked += 1
            if ref in BOX_MODELS:
                b = set_model(b, f"${{KIPRJMOD}}/{MODEL_DIR}/{ref}.wrl")
        keep.append(b)
    def net_of(bd):
        def f(c, r):
            net = strip_net.get(strip_of((bd, c, r)), "")
            return (codes[net], net) if net else None
        return f

    boards = [footprint_text(ref, title, ORIGIN[ref], net_of(ref)) for ref, (title, _, _) in BOARDS.items()]
    head = s[: s.index("(", 1)]
    open(dst, "w").write(head + "\n\t".join(keep + boards + [wires_footprint(jumpers)] + copper(jumpers, strip_net, codes) + annotations()
                                            + outline(part_boxes(fps))) + "\n)\n")
    models = os.path.join(os.path.dirname(os.path.abspath(dst)), MODEL_DIR)
    os.makedirs(models, exist_ok=True)
    open(os.path.join(models, "Breadboard_830.wrl"), "w").write(breadboard_wrl())
    open(os.path.join(models, "jumpers.wrl"), "w").write(jumpers_wrl(jumpers))
    for ref, (height, color) in BOX_MODELS.items():
        open(os.path.join(models, f"{ref}.wrl"), "w").write(box_wrl(fps[ref], height, color))
    pro = os.path.splitext(dst)[0] + ".kicad_pro"
    if os.path.exists(pro):
        write_project(pro, codes)
    problems += drc(dst)
    kept = sum(1 for j in jumpers if j[3] in [w[3] for w in old])
    print(f"placed {len(PLACE)} parts on {len(BOARDS)} boards, {len(OFFBOARD)} off board, "
          f"{len(jumpers)} wires ({kept} kept, {len(jumpers) - kept} routed)")
    print("problems:", problems or "none")
    print("courtyard overlaps:", courtyard_overlaps(fps) or "none")
    unplaced = sorted(set(fps) - placed)  # counted from the footprints written, not from PLACE
    print("unplaced:", " ".join(unplaced) or "none")
    return 1 if problems or unplaced else 0


def do_ibom(pcb):
    __import__("subprocess").run(
        [KICAD_PYTHON, IBOM, "--no-browser", "--include-tracks", "--include-nets", "--show-fabrication",
         "--layer-view", "FB", "--bom-view", "left-right", "--dest-dir", "bom", "--name-format", "ibom", pcb],
        check=True, capture_output=True)
    s = open(pcb).read()
    codes = {name: int(n) for n, name in re.findall(r'^\t\(net (\d+) "([^"]*)"\)', s, re.M)}
    inner = [[*p, *q, net] for net, _, _, path, layer in existing_wires(s, codes) if layer != "F.Cu"
             for p, q in zip(path, path[1:])]
    colors = {net: "#%02x%02x%02x" % GROUP_COLORS[group(net)] for net in codes if net and group(net)}
    html = os.path.join(os.path.dirname(pcb), "bom", "ibom.html")
    page = open(html).read()
    assert "</body>" in page
    open(html, "w").write(page.replace("</body>", IBOM_JS % (json.dumps(inner), json.dumps(colors), WIRE_W)
                                       + "</body>", 1))
    print(f"wrote {html}: {len(colors)} net colors, {len(inner)} inner-layer segments")


if __name__ == "__main__":
    cmd = sys.argv[1]
    if cmd == "ibom":
        do_ibom(sys.argv[2])
    elif cmd == "footprint":
        open(f"{sys.argv[2]}/Breadboard_830.kicad_mod", "w").write(footprint_text() + "\n")
    else:
        sys.exit(do_layout(sys.argv[2], sys.argv[3], "--reroute" in sys.argv))
