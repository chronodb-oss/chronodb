#!/usr/bin/env python3
"""Draws the logo and the README images, each for light and dark pages.

    python3 docs/img/build.py            # SVG files
    python3 docs/img/build.py --social   # also social-preview.png, needs Chrome (see CHROME)

Standard library only. Edit this file, not the SVGs.

In the pictures of time, amber is a moment in the past and teal is now.
"""
import html
import math
import os
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
SANS = "ui-sans-serif, -apple-system, 'Segoe UI', Helvetica, Arial, sans-serif"
MONO = "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace"

THEMES = {
    "light": dict(ink="#17202B", soft="#5B6673", line="#CBD2DA", faint="#EEF1F4", panel="#FFFFFF", page="#F8F9FB",
                  amber="#D9731A", amber_fill="#FCEBDA", teal="#0F8079", teal_fill="#DCF1EF"),
    "dark": dict(ink="#EDF1F5", soft="#9BA7B4", line="#36414D", faint="#1D252E", panel="#161D25", page="#10161D",
                 amber="#F5A254", amber_fill="#3C2A19", teal="#4FC7BC", teal_fill="#15363A"),
}


# ---- Shapes ---------------------------------------------------------------------------------

def text(x, y, s, fill, size=15, anchor="start", weight=400, font=SANS, extra=""):
    return (f'<text x="{x:g}" y="{y:g}" fill="{fill}" font-family="{font}" font-size="{size}" '
            f'font-weight="{weight}" text-anchor="{anchor}" {extra}>{html.escape(s)}</text>')


def box(x, y, w, h, fill, stroke="none", r=10, width=1.5, extra=""):
    return f'<rect x="{x:g}" y="{y:g}" width="{w:g}" height="{h:g}" rx="{r}" fill="{fill}" stroke="{stroke}" stroke-width="{width}" {extra}/>'


def path(d, stroke, width=1.5, extra=""):
    return f'<path d="{d}" fill="none" stroke="{stroke}" stroke-width="{width}" stroke-linecap="round" stroke-linejoin="round" {extra}/>'


def dot(x, y, r, fill, stroke="none", width=0):
    return f'<circle cx="{x:g}" cy="{y:g}" r="{r:g}" fill="{fill}" stroke="{stroke}" stroke-width="{width}"/>'


def arrow(x, y1, y2, color):
    """A vertical arrow from y1 to y2."""
    s = 5 if y2 > y1 else -5
    return path(f"M{x:g} {y1:g}V{y2:g}M{x - 5:g} {y2 - s:g}L{x:g} {y2:g}L{x + 5:g} {y2 - s:g}", color)


def svg(width, height, title, body):
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {width:g} {height:g}" role="img">'
            f"<title>{html.escape(title)}</title>\n" + "\n".join(body) + "\n</svg>\n")


# ---- Logo -----------------------------------------------------------------------------------

def mark(cx, cy, size, ring, accent):
    """An open ring, read as a C and as a clock. Its hand is an edge between two nodes."""
    u = size / 100
    r, a = 38 * u, math.radians(45)
    point = lambda angle: (cx + r * math.cos(angle), cy + r * math.sin(angle))
    (x1, y1), (x2, y2), (nx, ny) = point(-a - math.radians(33)), point(a), point(-a)
    return [path(f"M{x1:.2f} {y1:.2f}A{r:.2f} {r:.2f} 0 1 0 {x2:.2f} {y2:.2f}", ring, 12 * u),
            path(f"M{cx:.2f} {cy:.2f}L{nx:.2f} {ny:.2f}", accent, 7 * u),
            dot(cx, cy, 8.5 * u, accent), dot(nx, ny, 11.5 * u, accent)]


def wordmark(x, base, r, color):
    """The letters of "chronodb", built from one circle and one stem. Returns the shapes and the end."""
    w, asc = r * 0.46, r * 3.3
    k = r * math.cos(math.radians(48))
    o = f"M{{0:.2f}} {base - r:.2f}a{r} {r} 0 1 0 {2 * r} 0a{r} {r} 0 1 0 {-2 * r} 0"
    arch = f"V{base:.2f}M{{0:.2f}} {base - r:.2f}a{r} {r} 0 0 1 {2 * r} 0V{base:.2f}"
    s = r * math.sin(math.radians(48))
    shapes = {  # path, width, left side round, right side round
        "c": (lambda x: f"M{x + r + k:.2f} {base - r - s:.2f}A{r} {r} 0 1 0 {x + r + k:.2f} {base - r + s:.2f}", r + k, 1, 1),
        "h": (lambda x: f"M{x:.2f} {base - asc:.2f}" + arch.format(x), 2 * r, 0, 0),
        "r": (lambda x: f"M{x:.2f} {base - 2 * r:.2f}V{base:.2f}M{x:.2f} {base - r:.2f}A{r} {r} 0 0 1 {x + r + k * .55:.2f} {base - r - math.sqrt(r * r - (k * .55) ** 2):.2f}", r + k * .55, 0, 1),
        "o": (lambda x: o.format(x), 2 * r, 1, 1),
        "n": (lambda x: f"M{x:.2f} {base - 2 * r:.2f}" + arch.format(x), 2 * r, 0, 0),
        "d": (lambda x: o.format(x) + f"M{x + 2 * r:.2f} {base - asc:.2f}V{base:.2f}", 2 * r, 1, 0),
        "b": (lambda x: o.format(x) + f"M{x:.2f} {base - asc:.2f}V{base:.2f}", 2 * r, 0, 1),
    }
    out, previous = [], None
    for letter in "chronodb":
        draw, width, left, right = shapes[letter]
        if previous is not None:
            x += w + r * (0.76 - 0.17 * (previous + left))
        out.append(path(draw(x), color, w))
        x, previous = x + width, right
    return out, x


def logo():
    t = THEMES["dark"]
    return svg(128, 128, "ChronoDB", [box(0, 0, 128, 128, t["page"], r=30)] + mark(64, 64, 88, t["ink"], t["amber"]))


def lockup(t):
    letters, end = wordmark(136, 81, 17, t["ink"])
    return svg(end + 10, 112, "ChronoDB", mark(56, 56, 104, t["ink"], t["amber"]) + letters)


# ---- Hero -----------------------------------------------------------------------------------

def hero_body(t, top=0):
    """One person's facts over time, and what two moments return."""
    year = lambda y: 330 + (y - 2022) * 150
    then, now = year(2023.79), year(2026.9)
    rows = [("works_at", [("Acme", 2022, 2024.25), ("Globex", 2024.25, None)]),
            ("lives_in", [("Berlin", 2022, 2023), ("Lisbon", 2023, 2025.1), ("Oslo", 2025.1, None)]),
            ("reports_to", [("Mira", 2022, 2022.75), ("Ines", 2022.75, 2025.6), ("Theo", 2025.6, None)])]
    y0, step, h = top + 118, 86, 50
    middle = y0 + step + h / 2
    end = 1140
    out = [f'<defs><linearGradient id="open" x1="0" x2="1"><stop offset="0.6" stop-color="{t["teal_fill"]}"/><stop offset="1" stop-color="{t["teal_fill"]}" stop-opacity="0"/></linearGradient>'
           f'<linearGradient id="edge" gradientUnits="userSpaceOnUse" x1="{now}" x2="{end}" y1="0" y2="0"><stop offset="0.25" stop-color="{t["teal"]}"/><stop offset="1" stop-color="{t["teal"]}" stop-opacity="0"/></linearGradient></defs>']
    bottom = y0 + 2 * step + h
    for y in range(2022, 2027):
        out += [path(f"M{year(y):g} {top + 92}V{bottom + 20:g}", t["line"], 1, 'stroke-dasharray="1 6"'),
                text(year(y), bottom + 46, str(y), t["soft"], 15, "middle")]
    for i, (relation, versions) in enumerate(rows):
        y = y0 + i * step
        c = y + h / 2
        out.append(path(f"M92 {middle:g}C150 {middle:g} 130 {c:g} 186 {c:g}", t["line"], 2))
        out.append(text(196, c + 5, relation, t["soft"], 15, font=MONO))
        for value, a, b in versions:
            x1, x2 = year(a) + 3, (year(b) - 3 if b else end)
            is_then, is_now = x1 < then < x2, b is None
            fill, stroke, ink = (t["amber_fill"], t["amber"], t["ink"]) if is_then else (t["faint"], "none", t["soft"])
            if is_now:
                out.append(path(f"M{x2:g} {y:g}H{x1 + 10:g}q-10 0 -10 10V{y + h - 10:g}q0 10 10 10H{x2:g}", "url(#edge)", 2, "").replace('fill="none"', 'fill="url(#open)"'))
                ink = t["ink"]
            else:
                out.append(box(x1, y, x2 - x1, h, fill, stroke, 10, 2))
            out.append(text(x1 + 18, c + 6, value, ink, 18, weight=600 if is_then or is_now else 400))
    out += [dot(74, middle, 32, t["ink"]), text(74, middle + 6, "Ada", t["page"], 18, "middle", 600)]
    for x, label, color, width in ((then, "valid_at = Oct 2023", t["amber"], 196), (now, "valid_at = now", t["teal"], 148)):
        out.append(path(f"M{x:g} {top + 76}V{bottom + 20:g}", color, 2))
        out += [dot(x, y0 + i * step + h, 5.5, color, t["page"], 2.5) for i in range(3)]
        out += [box(x - width / 2, top + 42, width, 34, color, r=17), text(x, top + 64, label, t["page"], 15, "middle", 600, MONO)]
    return out, bottom + 74


def hero(t):
    body, height = hero_body(t)
    return svg(1180, height, "Facts about Ada change over the years. A search at October 2023 finds Acme, Lisbon and Ines. The same search now finds Globex, Oslo and Theo.",
               [box(0.75, 0.75, 1178.5, height - 1.5, t["page"], t["line"], 18)] + body)


# ---- Two clocks -----------------------------------------------------------------------------

def two_clocks(t):
    """Valid time to the right, commit time up. Months are Jan = 0 .. Jun = 5."""
    x, y = (lambda m: 130 + m * 96), (lambda m: 356 - m * 52)
    end, top = x(6), y(6)
    out = [box(0.75, 0.75, 1078.5, 438.5, t["page"], t["line"], 18)]
    out += [box(x(0) + 4, y(3) + 3, end - x(0) - 4, y(0) - y(3) - 7, t["amber_fill"], t["amber"], width=2),
            box(x(0) + 4, top, x(2) - x(0) - 7, y(3) - top - 3, t["faint"], t["line"], width=2),
            box(x(2) + 3, top, end - x(2) - 3, y(3) - top - 3, t["teal_fill"], t["teal"], width=2),
            text(x(0) + 24, y(0) - 22, "Acme, with no known end", t["ink"], 16, weight=600),
            text(x(0) + 24, top + 32, "Acme, until March", t["soft"], 16),
            text(x(2) + 22, top + 32, "Globex, from March", t["ink"], 16, weight=600)]
    out += [path(f"M{x(0):g} {top - 6:g}V{y(0):g}H{end + 6:g}", t["soft"])]
    for i, m in enumerate(("Jan", "Feb", "Mar", "Apr", "May", "Jun")):
        out += [text(x(i) + (0 if i else 4), y(0) + 24, m, t["soft"], 14, "middle"), text(x(0) - 14, y(i) + 5, m, t["soft"], 14, "end")]
    out += [text((x(0) + end) / 2, y(0) + 54, "valid time: when it was true", t["ink"], 15, "middle"),
            text(48, (top + y(0)) / 2, "commit time: when we recorded it", t["ink"], 15, "middle", extra=f'transform="rotate(-90 48 {(top + y(0)) / 2:g})"')]
    points = ((4.35, t["teal"], "Known today", "valid_at = mid March", "", "Globex"), (1.75, t["amber"], "Known in late February", "valid_at = mid March", "as_of = late February", "Acme"))
    for commit, color, title, line1, line2, answer in points:
        px, py = x(2.45), y(commit)
        out += [path(f"M{px:g} {py:g}H760", color, 2, 'stroke-dasharray="2 6"'), dot(px, py, 9, color, t["page"], 3), dot(760, py, 4, color),
                text(784, py - 14, title, t["ink"], 17, weight=600), text(784, py + 9, line1, t["soft"], 14, font=MONO)]
        if line2:
            out.append(text(784, py + 30, line2, t["soft"], 14, font=MONO))
        ay = py + (58 if line2 else 37)
        out.append(text(784, ay, f"\u2192 {answer}", color, 17, weight=600))
    return svg(1080, 440, "In April we record that Ada moved from Acme to Globex in March. Asked about mid March, the database answers Globex today, and Acme as of late February.", out)


# ---- Architecture ---------------------------------------------------------------------------

def architecture(t):
    out = [box(0.75, 0.75, 1078.5, 658.5, t["page"], t["line"], 18)]
    cap = lambda x, y, s: text(x, y, s, t["soft"], 13, weight=600)

    def card(x, y, w, h, title, lines, color=None, mono=False):
        out.append(box(x, y, w, h, t["panel"], color or t["line"]))
        out.append(text(x + 18, y + 29, title, t["ink"], 16, weight=600, font=MONO if mono else SANS))
        for i, s in enumerate(lines):
            out.append(text(x + 18, y + 51 + i * 19, s, t["soft"], 13.5))

    # Entry points
    card(36, 36, 376, 70, "chronod", ["gRPC server"], mono=True)
    card(436, 36, 376, 70, "engine", ["in-process, for code in this module"], mono=True)
    card(852, 36, 192, 70, "chronicle", ["offline inspector"], mono=True)
    out += [arrow(224, 106, 138, t["soft"]), arrow(624, 106, 138, t["soft"])]

    # One query
    out += [box(36, 142, 776, 196, t["faint"], r=14), cap(56, 170, "One query")]
    steps = [("1  Tags", ["keep the edges that", "carry every tag"]), ("2  Vectors", ["walk or scan, by", "estimated cost"]),
             ("3  Rows", ["load the edges", "that were found"]), ("4  Graph", ["optional: walk on", "from each hit"])]
    width, gap = 166, 24
    xs = [56 + i * (width + gap) for i in range(4)]
    for i, (title, lines) in enumerate(steps):
        card(xs[i], 186, width, 88, title, lines)
        if i:
            out.append(path(f"M{xs[i] - 19} 230H{xs[i] - 5}M{xs[i] - 10} 225L{xs[i] - 5} 230L{xs[i] - 10} 235", t["soft"]))
    out += [path(f"M{xs[1]} 296H{xs[3] + width}", t["amber"], 2)] + [dot(xs[i] + width / 2, 296, 4.5, t["amber"], t["faint"], 2) for i in (1, 3)]
    out.append(text((xs[1] + xs[3] + width) / 2, 321, "the same valid_at and as_of", t["ink"], 13.5, "middle", font=MONO))

    # Memory
    card(36, 392, 186, 92, "Tag bitmaps", ["Roaring, one per tag"])
    card(246, 392, 212, 92, "Vector index", ["HNSW graph, revisions", "of a fact share a node"])
    out += [arrow(xs[0] + 40, 274, 388, t["soft"]), arrow(xs[1] + 40, 338, 388, t["soft"])]
    out += [text(xs[0] + 52, 369, "intersect", t["soft"], 13), text(xs[1] + 52, 369, "search", t["soft"], 13)]

    # Disk
    out += [box(36, 536, 1008, 92, t["panel"], t["line"]), text(56, 566, "BadgerDB", t["ink"], 16, weight=600), text(146, 566, "the only source of truth", t["soft"], 13.5)]
    x = 56
    for keys, label, step in (("e:", "current", 100), ("v:", "earlier versions", 156), ("g: r: G: R:", "links", 158), ("t: c:", "times", 116), ("a: k: n:", "names", 140), ("m:", "settings", 0)):
        out += [text(x, 602, keys, t["teal"], 13.5, font=MONO, weight=600), text(x + len(keys) * 8.3 + 8, 602, label, t["soft"], 13.5)]
        x += step + 26
    out += [arrow(xs[2] + width / 2, 338, 532, t["soft"]), arrow(xs[3] + width / 2, 338, 532, t["soft"]), arrow(948, 106, 532, t["soft"]),
            text(xs[2] + width / 2 + 12, 369, "read", t["soft"], 13), text(xs[3] + width / 2 + 12, 369, "follow links", t["soft"], 13), text(936, 369, "inspect", t["soft"], 13, "end")]
    out += [arrow(129, 536, 488, t["teal"]), arrow(352, 536, 488, t["teal"]), text(141, 517, "rebuilt on open", t["soft"], 13), text(364, 517, "corrected on open", t["soft"], 13)]
    return svg(1080, 660, "chronod and the in-process engine share one executor. A query filters by tags, searches vectors by graph walk or scan, loads rows and optionally walks the graph, all at the same valid_at and as_of. Bitmaps and the vector index live in memory and are rebuilt or corrected from BadgerDB, which chronicle reads directly.", out)


# ---- Social preview -------------------------------------------------------------------------

def social():
    t = THEMES["dark"]
    letters, end = wordmark(166, 107, 19, t["ink"])
    body, _ = hero_body(t, 176)
    return svg(1280, 640, "ChronoDB", [box(0, 0, 1280, 640, t["page"], r=0)] + mark(92, 80, 104, t["ink"], t["amber"]) + letters +
               [text(1220, 92, "A database for facts that change", t["soft"], 25, "end"), f'<g transform="translate(46 0)">'] + body + ["</g>"])


def main():
    (HERE / "logo.svg").write_text(logo())
    for theme, t in THEMES.items():
        for name, draw in (("wordmark", lockup), ("hero", hero), ("two-clocks", two_clocks), ("architecture", architecture)):
            (HERE / f"{name}-{theme}.svg").write_text(draw(t))
    if "--social" in sys.argv:
        chrome = os.environ.get("CHROME", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
        with tempfile.TemporaryDirectory() as tmp:
            page = Path(tmp) / "social.html"
            page.write_text(f'<!doctype html><style>body{{margin:0}}svg{{display:block}}</style>{social().replace("<svg ", "<svg width=1280 height=640 ", 1)}')
            subprocess.run([chrome, "--headless", "--disable-gpu", "--hide-scrollbars", f"--user-data-dir={tmp}/profile", "--window-size=1280,640",
                            f"--screenshot={HERE / 'social-preview.png'}", page.as_uri()], check=True, timeout=60, stderr=subprocess.DEVNULL)


if __name__ == "__main__":
    main()
