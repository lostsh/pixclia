#!/usr/bin/env python3
"""Draw the README visuals (docs/assets/*.svg) from the benchmark results.

Inputs: bench/results/json/*.hf.json and *.meta.json (bench/run.sh) and
bench/results/viz.json (bench/viz/measure.sh). Standard library only.

Every SVG carries its own light and dark colours (a prefers-color-scheme
media query), so it reads on GitHub in either theme. Colours: rawroom is the
one accent (blue); other tools are de-emphasised gray and always carry a
visible name and value, so identity never rests on colour alone. The
speed-up matrix uses a single-hue ordinal blue ramp (validated with the
dataviz palette validator in both modes).

Usage: python3 bench/viz/make.py
"""
import json
import os
from html import escape

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
RES = os.path.join(ROOT, "bench", "results")
OUT = os.path.join(ROOT, "docs", "assets")

TOOLS = ["rawroom", "rawpy", "libraw", "libvips", "imagemagick", "darktable", "rawtherapee"]
NAMES = {"rawroom": "rawroom", "libraw": "LibRaw", "libvips": "libvips",
         "imagemagick": "ImageMagick", "darktable": "darktable", "rawtherapee": "RawTherapee",
         "rawpy": "rawpy"}
FONT = "system-ui,-apple-system,'Segoe UI',Helvetica,Arial,sans-serif"
MONO = "ui-monospace,SFMono-Regular,Menlo,Consolas,monospace"

# Light and dark values for every role used by the drawings.
ROLES = {
    "bg": ("#fcfcfb", "#1a1a19"), "card": ("#f4f3ef", "#242422"),
    "ink": ("#0b0b0b", "#f0efec"), "ink2": ("#52514e", "#c3c2b7"), "muted": ("#76756f", "#9a9992"),
    "grid": ("#e1e0d9", "#2c2c2a"), "axis": ("#c3c2b7", "#383835"), "line": ("#d6d5ce", "#3a3a37"),
    "acc": ("#2a78d6", "#3987e5"), "oth": ("#8f8e88", "#6b6a65"), "accw": ("#2a78d61a", "#3987e526"),
}
RAMP = {  # ordinal, low -> high; text colour per step
    "light": ["#86b6ef", "#5598e7", "#2a78d6", "#1c5cab", "#104281"],
    "dark": ["#184f95", "#256abf", "#3987e5", "#6da7ec", "#b7d3f6"],
    "tl": ["#0b0b0b", "#ffffff", "#ffffff", "#ffffff", "#ffffff"],
    "td": ["#ffffff", "#ffffff", "#ffffff", "#0b0b0b", "#0b0b0b"],
}


def style():
    light, dark = [], []
    for k, (l, d) in ROLES.items():
        light.append(f".f-{k}{{fill:{l}}}.s-{k}{{stroke:{l}}}")
        dark.append(f".f-{k}{{fill:{d}}}.s-{k}{{stroke:{d}}}")
    for i in range(5):
        light.append(f".r{i}{{fill:{RAMP['light'][i]}}}.rt{i}{{fill:{RAMP['tl'][i]}}}")
        dark.append(f".r{i}{{fill:{RAMP['dark'][i]}}}.rt{i}{{fill:{RAMP['td'][i]}}}")
    return ("<style>text{font-family:%s}.mono{font-family:%s}.tab{font-variant-numeric:tabular-nums}%s"
            "@media (prefers-color-scheme:dark){%s}</style>") % (FONT, MONO, "".join(light), "".join(dark))


class SVG:
    def __init__(self, w, h, title, desc):
        self.w, self.h, self.parts = w, h, []
        self.head = (f'<svg xmlns="http://www.w3.org/2000/svg" width="{w}" height="{h}" viewBox="0 0 {w} {h}" '
                     f'role="img" aria-labelledby="t d"><title id="t">{escape(title)}</title>'
                     f'<desc id="d">{escape(desc)}</desc>{style()}'
                     f'<rect class="f-bg" width="{w}" height="{h}" rx="12"/>')

    def add(self, s):
        self.parts.append(s)

    def text(self, x, y, s, size=13, cls="f-ink", anchor="start", weight=400, extra=""):
        self.add(f'<text x="{x:.1f}" y="{y:.1f}" font-size="{size}" class="{cls}" text-anchor="{anchor}" '
                 f'font-weight="{weight}" {extra}>{escape(str(s))}</text>')

    def rect(self, x, y, w, h, cls, rx=0):
        self.add(f'<rect x="{x:.1f}" y="{y:.1f}" width="{max(w, 0):.1f}" height="{h:.1f}" rx="{rx}" class="{cls}"/>')

    def line(self, x1, y1, x2, y2, cls="s-grid", w=1):
        self.add(f'<line x1="{x1:.1f}" y1="{y1:.1f}" x2="{x2:.1f}" y2="{y2:.1f}" class="{cls}" stroke-width="{w}"/>')

    def bar(self, x, y, w, h, cls):
        """Horizontal bar: square at the baseline, 4 px rounded data-end."""
        r = min(4, w / 2, h / 2)
        self.add(f'<path class="{cls}" d="M{x:.1f},{y:.1f}h{w - r:.1f}a{r},{r} 0 0 1 {r},{r}v{h - 2 * r:.1f}'
                 f'a{r},{r} 0 0 1 -{r},{r}h-{w - r:.1f}z"/>')

    def save(self, name):
        os.makedirs(OUT, exist_ok=True)
        with open(os.path.join(OUT, name), "w") as f:
            f.write(self.head + "".join(self.parts) + "</svg>\n")
        print("wrote docs/assets/" + name)


def tw(s, size):  # rough text width for layout
    return len(str(s)) * size * 0.56


# ------------------------------------------------------------------ data

def load():
    d = {}
    for fn in os.listdir(os.path.join(RES, "json")):
        if not fn.endswith(".meta.json"):
            continue
        m = json.load(open(os.path.join(RES, "json", fn)))
        if m.get("status") != "ok":
            continue
        hf = os.path.join(RES, "json", fn.replace(".meta.json", ".hf.json"))
        if not os.path.exists(hf):
            continue
        r = json.load(open(hf))["results"][0]
        d[(m["task"], m["case"], m["tool"])] = {"mean": r["mean"], "rss": m.get("rss_kb", 0) / 1e6}
    return d


def fmt_s(v):
    return f"{v * 1000:.0f} ms" if v < 0.1 else (f"{v:.2f} s" if v < 10 else f"{v:.1f} s")


# ------------------------------------------------------------------ bar panels

def panels(name, title, subtitle, items, d, cols=3, note=""):
    """items: [(task, case, panel title)]. Small multiples of horizontal bars."""
    pw, row, top = 300, 24, 104
    data = []
    for task, case, ptitle in items:
        rows = sorted(((t, d[(task, case, t)]["mean"]) for t in TOOLS if (task, case, t) in d), key=lambda r: r[1])
        data.append((ptitle, rows))
    nrows = max(len(r) for _, r in data)
    ph = 44 + nrows * row
    grid_rows = (len(data) + cols - 1) // cols
    W = 32 + cols * pw + (cols - 1) * 24 + 32
    H = top + grid_rows * (ph + 24) + (28 if note else 8)
    s = SVG(W, H, title, subtitle)
    s.text(32, 44, title, 22, weight=650)
    s.text(32, 70, subtitle, 13.5, "f-ink2")
    for i, (ptitle, rows) in enumerate(data):
        px = 32 + (i % cols) * (pw + 24)
        py = top + (i // cols) * (ph + 24)
        s.rect(px, py, pw, ph, "f-card", 10)
        s.text(px + 14, py + 24, ptitle, 13.5, weight=600)
        mx = max(v for _, v in rows)
        lx, bx = px + 14, px + 104
        bw = pw - 104 - 62
        for j, (t, v) in enumerate(rows):
            y = py + 40 + j * row
            acc = t == "rawroom"
            s.text(lx, y + 12, NAMES[t], 12, "f-ink" if acc else "f-ink2", weight=650 if acc else 400)
            w = max(3, bw * v / mx)
            s.bar(bx, y + 2, w, 13, "f-acc" if acc else "f-oth")
            s.text(bx + w + 6, y + 12.5, fmt_s(v), 11.5, "f-ink tab" if acc else "f-ink2 tab",
                   weight=650 if acc else 400)
    if note:
        s.text(32, H - 18, note, 11.5, "f-muted")
    s.save(name)


# ------------------------------------------------------------------ speed-up matrix

def speedup(d):
    rows = [("T1", "ARW", "RAW → JPEG · Sony ARW"), ("T1", "CR3", "RAW → JPEG · Canon CR3"),
            ("T1", "CR2", "RAW → JPEG · Canon CR2"), ("T1", "DNG", "RAW → JPEG · DNG"),
            ("T1", "RW2", "RAW → JPEG · Panasonic RW2"), ("T1", "RW2-GX80", "RAW → JPEG · Panasonic GX80"),
            ("T2", "ARW", "RAW preview · Sony ARW"), ("T2", "CR3", "RAW preview · Canon CR3"),
            ("T2", "DNG", "RAW preview · DNG"), ("T2", "RW2", "RAW preview · Panasonic RW2"),
            ("T3", "jpeg24", "24 MP JPEG + .cube LUT"), ("T4", "jpeg24", "Edit + resize 2048 px"),
            ("T4n", "jpeg24", "Edit, full size"), ("T5", "batch20", "Batch 20 × 24 MP, resize"),
            ("T5n", "batch20", "Batch 20 × 24 MP, full size")]
    cols = [t for t in TOOLS if t != "rawroom"]
    bins = [2, 3, 5, 10]
    cw, rh, lx, top = 112, 30, 250, 128
    W = lx + len(cols) * cw + 32
    H = top + len(rows) * rh + 70
    s = SVG(W, H, "How many times faster rawroom is, per task and tool",
            "Each cell is the other tool's mean time divided by rawroom's. Higher is better for rawroom.")
    s.text(32, 44, "How many times faster rawroom is", 22, weight=650)
    s.text(32, 70, "Other tool's mean wall time ÷ rawroom's, same task, same machine. Every cell is > 1×.", 13.5,
           "f-ink2")
    for j, t in enumerate(cols):
        s.text(lx + j * cw + cw / 2, top - 14, NAMES[t], 12.5, "f-ink2", "middle", 600)
    for i, (task, case, label) in enumerate(rows):
        y = top + i * rh
        s.text(32, y + 19, label, 12.5)
        p = d.get((task, case, "rawroom"))
        for j, t in enumerate(cols):
            x = lx + j * cw
            o = d.get((task, case, t))
            if not p or not o:
                s.rect(x + 2, y + 2, cw - 4, rh - 4, "f-card", 3)
                s.text(x + cw / 2, y + 19, "n/a", 11.5, "f-muted", "middle")
                continue
            v = o["mean"] / p["mean"]
            b = sum(v >= k for k in bins)
            s.rect(x + 2, y + 2, cw - 4, rh - 4, f"r{b}", 3)
            s.text(x + cw / 2, y + 19.5, f"{v:.1f}×", 12.5, f"rt{b} tab", "middle", 600)
    # legend
    ly = H - 34
    s.text(32, ly + 12, "Faster by", 12, "f-ink2")
    labels = ["< 2×", "2–3×", "3–5×", "5–10×", "≥ 10×"]
    for i, l in enumerate(labels):
        x = 110 + i * 92
        s.rect(x, ly, 26, 16, f"r{i}", 3)
        s.text(x + 32, ly + 12.5, l, 12, "f-ink2")
    s.text(W - 32, ly + 12, "n/a: the tool cannot do the task", 11.5, "f-muted", "end")
    s.save("speedup-matrix.svg")


# ------------------------------------------------------------------ scaling

def scaling(v):
    W, H = 980, 440
    s = SVG(W, H, "Parallel scaling", "Single-image speed-up with cores, and batch throughput with --jobs.")
    s.text(32, 44, "Parallel everywhere: one image, or many", 22, weight=650)
    s.text(32, 70, "Left: one 24 MP Sony ARW → JPEG pinned to 1–8 cores. Right: 20 × 24 MP JPEGs (edit + resize) "
                   "with --jobs.", 12.5, "f-ink2")
    s.text(32, 88, f"{v['cpu']}: 4 performance + 4 low-power cores, so 8× is out of reach by design.", 12.5,
           "f-muted")

    def panel(x0, title, xs, ys, ymax, yfmt, ref=None, endlabel=""):
        pw, ph, y0 = 420, 250, 136
        s.text(x0, y0 - 14, title, 14, weight=600)
        L, B = x0 + 44, y0 + ph
        R = x0 + pw
        for k in range(5):
            yy = B - ph * k / 4
            s.line(L, yy, R, yy, "s-grid")
            s.text(L - 8, yy + 4, yfmt(ymax * k / 4), 11, "f-muted tab", "end")
        X = lambda i: L + 20 + (R - L - 40) * i / (len(xs) - 1)
        Y = lambda val: B - ph * val / ymax
        for i, xv in enumerate(xs):
            s.text(X(i), B + 20, str(xv), 11.5, "f-muted tab", "middle")
        if ref:
            pts = " ".join(f"{X(i):.1f},{Y(r):.1f}" for i, r in enumerate(ref))
            s.add(f'<polyline points="{pts}" fill="none" class="s-axis" stroke-width="1.5"/>')
            s.text(X(len(xs) - 1) - 6, Y(ref[-1]) + 16, "linear", 11, "f-muted", "end")
        pts = " ".join(f"{X(i):.1f},{Y(val):.1f}" for i, val in enumerate(ys))
        area = f"{X(0):.1f},{B} " + pts + f" {X(len(ys) - 1):.1f},{B}"
        s.add(f'<polygon points="{area}" class="f-accw"/>')
        s.add(f'<polyline points="{pts}" fill="none" class="s-acc" stroke-width="2" stroke-linejoin="round" '
              f'stroke-linecap="round"/>')
        for i, val in enumerate(ys):
            s.add(f'<circle cx="{X(i):.1f}" cy="{Y(val):.1f}" r="5" class="f-acc s-bg" stroke-width="2"/>')
        i = max(range(len(ys)), key=lambda k: ys[k])
        s.text(X(i) - 10, Y(ys[i]) - 12, endlabel, 13, "f-ink", "end", 650)
        return B

    c = v["raw_core_scaling"]
    xs = sorted(int(k) for k in c)
    sp = [c["1"] / c[str(k)] for k in xs]
    B = panel(32, "One RAW: speed-up vs cores", xs, sp, 8, lambda y: f"{y:.0f}×", ref=xs,
              endlabel=f"{sp[-1]:.1f}× · {c['1']:.1f} s → {c[str(xs[-1])]:.2f} s")
    s.text(32 + 44 + 188, B + 40, "cores", 11.5, "f-muted", "middle")
    b = v["batch_jobs_scaling"]
    js = sorted(int(k) for k in b)
    ips = [v["batch_count"] / b[str(k)] for k in js]
    best = max(ips)
    B = panel(528, "Batch of 20: images per second vs --jobs", js, ips, 8, lambda y: f"{y:.0f}/s",
              endlabel=f"{best:.1f} images/s")
    s.text(528 + 44 + 188, B + 40, "--jobs (images in flight)", 11.5, "f-muted", "middle")
    s.save("scaling.svg")


# ------------------------------------------------------------------ memory vs time

def memory(d):
    pts = [(t, d[("T1", "ARW", t)]) for t in TOOLS if ("T1", "ARW", t) in d]
    W, H = 760, 400
    s = SVG(W, H, "Time vs peak memory, Sony ARW to JPEG",
            "Mean wall time against peak resident memory for each tool on the same 24 MP raw.")
    s.text(32, 44, "Time vs memory: the trade-off, shown honestly", 22, weight=650)
    s.text(32, 70, "24 MP Sony ARW → full-size JPEG. Down and to the left is better.", 13.5, "f-ink2")
    L, R, T, B = 90, W - 40, 100, H - 64
    xmax, ymax = 10, 1.2
    for k in range(6):
        x = L + (R - L) * k / 5
        s.line(x, T, x, B)
        s.text(x, B + 20, f"{xmax * k / 5:.0f} s", 11, "f-muted tab", "middle")
    for k in range(5):
        y = B - (B - T) * k / 4
        s.line(L, y, R, y)
        s.text(L - 8, y + 4, f"{ymax * k / 4:.1f} GB", 11, "f-muted tab", "end")
    s.text((L + R) / 2, H - 22, "mean wall time", 11.5, "f-muted", "middle")
    for t, m in sorted(pts, key=lambda p: p[0] == "rawroom"):
        x = L + (R - L) * m["mean"] / xmax
        y = B - (B - T) * m["rss"] / ymax
        acc = t == "rawroom"
        s.add(f'<circle cx="{x:.1f}" cy="{y:.1f}" r="{7 if acc else 5.5}" class="{"f-acc" if acc else "f-oth"} s-bg" '
              f'stroke-width="2"/>')
        lab = f"{NAMES[t]}  {fmt_s(m['mean'])} · {m['rss'] * 1000:.0f} MB"
        anchor = "end" if x > R - 200 else "start"
        dx = -12 if anchor == "end" else 12
        s.text(x + dx, y + 4, lab, 12, "f-ink" if acc else "f-ink2", anchor, 650 if acc else 400)
    s.save("memory-vs-time.svg")


# ------------------------------------------------------------------ tokens

def tokens(v):
    cw, ch = v["contact_px"]
    sc = min(1, 1568 / max(cw, ch))
    sheet = round(cw * sc * ch * sc / 750)
    pw, ph = v["preview_px"]
    prev = round(pw * ph / 750)
    js = round(v["bytes_analyze"] / 3.5)
    n = v["batch_count"]
    rows = [(f"analyze --json (one photo, {v['bytes_analyze'] / 1000:.1f} KB)", js, True),
            (f"preview, one photo at {pw}×{ph}", prev, True),
            (f"contact sheet, {n} photos in one image", sheet, True),
            (f"{n} separate previews", prev * n, False)]
    W, H = 900, 300
    s = SVG(W, H, "Tokens an agent spends to judge photos",
            "Estimated model tokens for JSON measurements, one preview, one contact sheet, or separate previews.")
    s.text(32, 44, "Built for an agent's context window", 22, weight=650)
    s.text(32, 70, f"Estimated tokens to judge photos. Reviewing {n} edits as one contact sheet costs "
                   f"{prev * n / sheet:.0f}× fewer tokens than {n} previews.", 13.5, "f-ink2")
    mx = max(r[1] for r in rows)
    bx, bw = 330, W - 330 - 160
    for i, (lab, val, acc) in enumerate(rows):
        y = 104 + i * 40
        s.text(32, y + 15, lab, 12.5, "f-ink" if acc else "f-ink2")
        w = max(3, bw * val / mx)
        s.bar(bx, y + 3, w, 16, "f-acc" if acc else "f-oth")
        s.text(bx + w + 8, y + 16, f"≈ {val:,} tokens", 12, "f-ink tab" if acc else "f-ink2 tab", weight=600)
    s.text(32, H - 22, "Estimates: image tokens ≈ width × height / 750 after scaling to a 1568 px long edge "
                       "(published vision-model guidance); JSON ≈ 3.5 characters per token.", 11.5, "f-muted")
    s.save("agent-tokens.svg")


# ------------------------------------------------------------------ diagrams

def box(s, x, y, w, h, title, lines, accent=False, mono_title=True):
    s.rect(x, y, w, h, "f-card", 10)
    if accent:
        s.rect(x, y + 10, 3, h - 20, "f-acc", 1.5)
    s.text(x + 16, y + 26, title, 14.5, "f-ink" + (" mono" if mono_title else ""), weight=650)
    for i, l in enumerate(lines):
        s.text(x + 16, y + 48 + i * 18, l, 12, "f-ink2" if i else "f-ink2")


def arrow(s, x1, y1, x2, y2):
    s.line(x1, y1, x2, y2, "s-muted", 1.5)
    import math
    a = math.atan2(y2 - y1, x2 - x1)
    p = [(x2, y2), (x2 - 8 * math.cos(a - 0.45), y2 - 8 * math.sin(a - 0.45)),
         (x2 - 8 * math.cos(a + 0.45), y2 - 8 * math.sin(a + 0.45))]
    s.add('<polygon class="f-muted" points="%s"/>' % " ".join(f"{px:.1f},{py:.1f}" for px, py in p))


def agent_loop(v, d):
    W, H = 1240, 420
    s = SVG(W, H, "The agent loop", "The rawroom commands an AI agent chains, with measured latency for each.")
    s.text(32, 44, "The agent loop: decide with numbers, look once, ship", 22, weight=650)
    s.text(32, 70, "Each step is one command (or one MCP tool call) with --json output. Latencies measured on "
                   "24 MP inputs on the benchmark machine.", 13.5, "f-ink2")
    edit = d.get(("T1", "ARW", "rawroom"), {}).get("mean", 0)
    batch = d.get(("T5", "batch20", "rawroom"), {}).get("mean", 0)
    steps = [
        ("info", ["metadata, no pixel decode", f"{v['info_raw'] * 1000:.1f} ms (exiftool "
                                                f"{v['info_exiftool'] * 1000:.0f} ms)", f"{v['bytes_info']} B of JSON"]),
        ("analyze", ["EV, clipping, cast, noise,", "hints naming the params", f"{fmt_s(v['analyze_raw'])} (RAW)"]),
        ("auto", ["solves a recipe toward", "a look; reports limits", f"{fmt_s(v['auto_jpeg'])}"]),
        ("preview", ["1024 px to look at, from", "half-size RAW or embedded", f"{fmt_s(v['preview_raw'])} (RAW)"]),
        ("edit · batch", ["full size, recipe JSON,", "never overwrites inputs",
                          f"{fmt_s(edit)} RAW · {fmt_s(batch)} / 20"]),
        ("contact", [f"{v['batch_count']} results in one image", "numbered cells → files",
                     f"{fmt_s(v['contact_20'])} for {v['batch_count']}"]),
    ]
    bw, bh, gap, y = 180, 108, 18, 112
    for i, (t, lines) in enumerate(steps):
        x = 32 + i * (bw + gap)
        box(s, x, y, bw, bh, t, lines, accent=True)
        if i < len(steps) - 1:
            arrow(s, x + bw + 2, y + bh / 2, x + bw + gap - 2, y + bh / 2)
    # feedback arrow from contact back to auto
    x_auto = 32 + 2 * (bw + gap) + bw / 2
    x_con = 32 + 5 * (bw + gap) + bw / 2
    yb = y + bh + 34
    s.add(f'<path d="M{x_con:.1f},{y + bh + 2} V{yb} H{x_auto:.1f} V{y + bh + 10}" fill="none" class="s-muted" '
          f'stroke-width="1.5"/>')
    arrow(s, x_auto, y + bh + 14, x_auto, y + bh + 3)
    s.text((x_auto + x_con) / 2, yb + 18, "not right? fix the recipe, not the pixels, and re-run the batch", 12,
           "f-ink2", "middle")
    # interfaces strip
    iy = 318
    items = [("CLI", "rawroom edit IMG.CR3 -o out.jpg --json"), ("MCP", "claude mcp add rawroom -- rawroom mcp"),
             ("Recipe", '{"params":{"exposure":0.4},"resize":2048}')]
    iw = (W - 64 - 2 * 16) / 3
    for i, (k, cmd) in enumerate(items):
        x = 32 + i * (iw + 16)
        s.rect(x, iy, iw, 64, "f-card", 10)
        s.text(x + 16, iy + 24, k, 12, "f-muted", weight=600)
        s.text(x + 16, iy + 46, cmd, 12, "f-ink mono")
    s.text(32, H - 18, "Errors are JSON too ({\"error\":{code,message,hint}}) with fixed exit codes, so an agent can "
                       "recover without parsing prose.", 11.5, "f-muted")
    s.save("agent-loop.svg")


def architecture():
    W, H = 1040, 470
    s = SVG(W, H, "Where rawroom runs in parallel",
            "Every stage of one image is split across cores, and a batch keeps several images in flight.")
    s.text(32, 44, "Parallel at every stage, one static binary", 22, weight=650)
    s.text(32, 70, "Pure Go, standard library only, no cgo: the same binary runs on Linux, macOS, Windows and "
                   "FreeBSD, amd64 and arm64.", 13.5, "f-ink2")
    stages = [("decode", ["CR3 tiles + planes", "LJPEG tiles · ARW rows", "RW2 blocks · DNG strips"]),
              ("develop", ["levels · WB · highlights", "RCD demosaic, colour", "row bands"]),
              ("render", ["60 controls + LUT", "regional maps, curves", "fused into the encoder"]),
              ("encode", ["JPEG restart intervals", "encoded concurrently", "optimised Huffman"])]
    bw, bh, gap, y = 220, 150, 32, 104
    for i, (t, lines) in enumerate(stages):
        x = 32 + i * (bw + gap)
        s.rect(x, y, bw, bh, "f-card", 10)
        s.text(x + 16, y + 26, t, 15, "f-ink mono", weight=650)
        for k, l in enumerate(lines):
            s.text(x + 16, y + 48 + k * 18, l, 12, "f-ink2")
        # worker lanes
        for k in range(8):
            lw = (bw - 32) * (0.55 + 0.45 * ((k * 37 + i * 11) % 7) / 6)
            s.rect(x + 16, y + 106 + k * 4.5, lw, 2.5, "f-acc", 1)
        if i < len(stages) - 1:
            arrow(s, x + bw + 3, y + bh / 2, x + bw + gap - 3, y + bh / 2)
    s.text(32, y + bh + 22, "One image: each stage splits its work into tiles, planes or row bands across all cores "
                            "(the blue lanes).", 12, "f-ink2")
    # batch row
    by = 318
    s.rect(32, by, 220, 96, "f-card", 10)
    s.text(48, by + 26, "batch", 15, "f-ink mono", weight=650)
    s.text(48, by + 48, "jobs validated first,", 12, "f-ink2")
    s.text(48, by + 66, "memory-budgeted scheduler", 12, "f-ink2")
    arrow(s, 255, by + 48, 284, by + 48)
    for k in range(3):
        x = 288 + k * 138
        s.rect(x, by, 126, 96, "f-card", 10)
        s.text(x + 14, by + 26, f"image {k + 1}", 12.5, "f-ink", weight=600)
        for m in range(6):
            s.rect(x + 14, by + 42 + m * 7, 98 * (0.5 + 0.5 * ((m * 5 + k * 3) % 6) / 5), 3, "f-acc", 1.5)
    s.text(288 + 3 * 138 + 4, by + 44, "…", 22, "f-muted")
    x = 288 + 3 * 138 + 32
    s.rect(x, by, W - 32 - x, 96, "f-card", 10)
    s.text(x + 16, by + 26, "scales out", 15, "f-ink", weight=650)
    for k, l in enumerate(["one process per machine,", "or shard a folder across", "machines: recipes are pure"]):
        s.text(x + 16, by + 48 + k * 18, l, 12, "f-ink2")
    s.text(32, H - 18, "Many images: several in flight, each using every core; recipes are deterministic, so "
                       "shards on different machines give identical pixels.", 12, "f-ink2")
    s.save("architecture.svg")


def hero(d, v):
    W, H = 1040, 250
    s = SVG(W, H, "rawroom: the photo editor built for AI agents",
            "Headline numbers from the benchmark against darktable, RawTherapee, ImageMagick, libvips and LibRaw.")
    s.text(32, 54, "rawroom", 34, weight=700)
    s.text(32 + len("rawroom") * 34 * 0.68 + 10, 54, "the photo editor built for AI agents", 18, "f-ink2")
    s.text(32, 84, "RAW + JPEG · LUTs + presets · JSON + MCP · one static binary, every stage parallel", 13.5,
           "f-muted")
    t1 = [d[("T1", c, "rawroom")]["mean"] for c in ["ARW", "CR2", "CR3", "DNG", "RW2", "RW2-GX80"]]
    best = []
    for c in ["ARW", "CR2", "CR3", "DNG", "RW2", "RW2-GX80"]:
        o = [d[("T1", c, t)]["mean"] for t in TOOLS[1:] if ("T1", c, t) in d]
        best.append(min(o) / d[("T1", c, "rawroom")]["mean"])
    tiles = [(f"{min(best):.1f}–{max(best):.1f}×", "faster RAW → JPEG", "than the next-fastest tool"),
             (f"{v['info_raw'] * 1000:.0f} ms", "RAW metadata for an agent",
              f"{v['info_exiftool'] / v['info_raw']:.0f}× faster than exiftool"),
             (f"{v['preview_raw'] * 1000:.0f} ms", "RAW → 1024 px preview", "to look before committing"),
             (f"{v['batch_count']} → 1", "photos per review image", "one contact sheet, numbered")]
    tw_ = (W - 64 - 3 * 16) / 4
    for i, (big, l1, l2) in enumerate(tiles):
        x = 32 + i * (tw_ + 16)
        s.rect(x, 112, tw_, 110, "f-card", 12)
        s.text(x + 18, 160, big, 34, "f-ink", weight=650)
        s.text(x + 18, 186, l1, 13, "f-ink", weight=600)
        s.text(x + 18, 205, l2, 12, "f-ink2")
    s.add(f'<rect x="32" y="112" width="3" height="110" rx="1.5" class="f-acc"/>')
    s.save("hero.svg")


def main():
    d = load()
    v = json.load(open(os.path.join(RES, "viz.json")))
    hero(d, v)
    panels("bench-raw.svg", "RAW → full-size JPEG (q90), default development",
           "Mean wall time per command, lower is better. One representative file per format.",
           [("T1", "ARW", "Sony ARW · 24 MP"), ("T1", "CR3", "Canon CR3 · 20 MP"), ("T1", "CR2", "Canon CR2 · 30 MP"),
            ("T1", "DNG", "DNG · 24 MP"), ("T1", "RW2", "Panasonic RW2 · 24 MP"),
            ("T1", "RW2-GX80", "Panasonic GX80 · 16 MP")], d,
           note="LibRaw = dcraw_emu (single-threaded AHD) piped to vips for the JPEG. libvips cannot read RAW.")
    panels("bench-preview.svg", "RAW → 1024 px preview",
           "Each tool's fastest legitimate path to a preview an agent (or a person) can look at.",
           [("T2", "ARW", "Sony ARW"), ("T2", "CR3", "Canon CR3"), ("T2", "CR2", "Canon CR2"),
            ("T2", "DNG", "DNG"), ("T2", "RW2", "Panasonic RW2"), ("T2", "RW2-GX80", "Panasonic GX80")], d,
           note="rawroom uses the embedded preview when it is large enough, else a half-size develop.")
    panels("bench-jpeg.svg", "JPEG workflows: LUT, edit, batch",
           "24 MP JPEG inputs. Batches: 20 files, each tool using all cores the way a user would.",
           [("T3", "jpeg24", "33³ .cube LUT · 24 MP"), ("T4", "jpeg24", "Edit + resize 2048 px"),
            ("T4n", "jpeg24", "Edit, full size"), ("T5", "batch20", "Batch 20 · edit + resize"),
            ("T5n", "batch20", "Batch 20 · edit, full size")], d, cols=3,
           note="RawTherapee reads the equivalent HaldCLUT (no .cube support); libvips has no 3D LUT.")
    speedup(d)
    scaling(v)
    memory(d)
    tokens(v)
    agent_loop(v, d)
    architecture()


if __name__ == "__main__":
    main()
