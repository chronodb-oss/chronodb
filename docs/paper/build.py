#!/usr/bin/env python3
"""Draws the figures of the ChronoDB report from the archived results and renders it as PDF.

    python3 docs/paper/build.py            # figures, then PDF
    python3 docs/paper/build.py --figures  # figures only

Needs only the standard library, and Google Chrome or Chromium for the PDF (set CHROME to its
path if it is not found). It understands the Markdown that the report uses, not all of Markdown.
"""
import base64
import html
import json
import math
import os
import re
import shutil
import statistics
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
RUNS = HERE / "data" / "revisions"
SOURCE = HERE / "chronodb.md"
REVISIONS = (1, 5, 20, 50)

BLUE, ORANGE, AQUA = "#257de0", "#f47230", "#00b894"
INK, MUTED, GRID = "#191919", "#666666", "#e4e4e4"


# ---- SVG ------------------------------------------------------------------------------------

def text(x, y, s, anchor="start", size=11, fill=INK, weight="normal", extra=""):
    return (f'<text x="{x:.1f}" y="{y:.1f}" text-anchor="{anchor}" font-size="{size}" '
            f'font-weight="{weight}" fill="{fill}" {extra}>{html.escape(s)}</text>')


def line(x1, y1, x2, y2, stroke=GRID, width=1, extra=""):
    return f'<line x1="{x1:.1f}" y1="{y1:.1f}" x2="{x2:.1f}" y2="{y2:.1f}" stroke="{stroke}" stroke-width="{width}" {extra}/>'


def series(points, color, ring=False):
    path = " ".join(f"{x:.1f},{y:.1f}" for x, y in points)
    out = [] if ring else [f'<polyline points="{path}" fill="none" stroke="{color}" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"/>']
    for x, y in points:
        out.append(f'<circle cx="{x:.1f}" cy="{y:.1f}" r="7" fill="none" stroke="{color}" stroke-width="2"/>' if ring else
                   f'<circle cx="{x:.1f}" cy="{y:.1f}" r="4" fill="{color}" stroke="#ffffff" stroke-width="2" paint-order="stroke"/>')
    return "".join(out)


def legend(x, y, items):
    out = []
    for name, color, ring in items:
        out.append(f'<circle cx="{x + 5}" cy="{y - 4}" r="{5 if ring else 4}" fill="{"none" if ring else color}" stroke="{color}" stroke-width="2"/>')
        out.append(text(x + 15, y, name))
        x += 15 + len(name) * 5.9 + 18
    return "".join(out)


def svg(name, width, height, title, body):
    (HERE / "figures").mkdir(exist_ok=True)
    (HERE / "figures" / name).write_text(
        f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {width} {height}" role="img" '
        f'font-family="Helvetica, Arial, sans-serif"><title>{html.escape(title)}</title>'
        f'<rect width="{width}" height="{height}" fill="#ffffff"/>{"".join(body)}</svg>\n')


def log_scale(lo, hi, start, end):
    a, b = math.log10(lo), math.log10(hi)
    return lambda v: start + (math.log10(v) - a) / (b - a) * (end - start)


# ---- Figures --------------------------------------------------------------------------------

def load(name):
    return json.loads((RUNS / name).read_text())


def second_round(vectors):
    """Queries of the second round: (revisions, query, planner arm) -> list of results."""
    out = {}
    for run in load(f"2026-12-22-ec2-planner-{vectors}.json")["runs"]:
        for q in run["queries"]:
            name, _, arm = q["name"].partition(" / ")
            out.setdefault((run["revisions_per_fact"], name, arm), []).append(q)
    return out


def median(rows, field):
    return statistics.median(r[field] for r in rows)


def fig_clocks():
    # Commit time runs up, valid time to the right. Months are Jan = 0 .. Jun = 5.
    x = lambda month: 90 + month * 78
    y = lambda month: 262 - month * 40
    end, top = x(6) - 6, y(5.6)
    box = lambda x1, y1, x2, y2, fill: f'<rect x="{x1:.1f}" y="{y1:.1f}" width="{x2 - x1:.1f}" height="{y2 - y1:.1f}" rx="3" fill="{fill}" fill-opacity="0.16" stroke="{fill}" stroke-width="1.5"/>'
    body = [box(x(0) + 1, y(3) + 1, end, y(0) - 1, BLUE), box(x(0) + 1, top, x(2) - 1, y(3) - 1, BLUE), box(x(2) + 1, top, end, y(3) - 1, ORANGE)]
    body += [text(x(0) + 12, y(0.35), "Ada works at Acme, no known end"), text(x(0) + 12, y(5.05), "Acme, until March"), text(x(2) + 12, y(5.05), "Globex, from March")]
    body += [line(x(0), y(0), end + 8, y(0), INK), line(x(0), y(0), x(0), top - 8, INK)]
    for i, m in enumerate(("Jan", "Feb", "Mar", "Apr", "May", "Jun")):
        body += [text(x(i), y(0) + 16, m, "middle", fill=MUTED), text(x(0) - 10, y(i) + 4, m, "end", fill=MUTED)]
    body += [text((x(0) + end) / 2, y(0) + 36, "Valid time: when it was true", "middle"),
             text(28, (y(0) + top) / 2, "Commit time: when it was recorded", "middle", extra=f'transform="rotate(-90 28 {(y(0) + top) / 2:.1f})"')]
    for n, commit, answer in ((1, 4.2, "Globex"), (2, 2.5, "Acme")):
        cx, cy = x(2.5), y(commit)
        body += [f'<circle cx="{cx}" cy="{cy}" r="9" fill="{INK}" stroke="#ffffff" stroke-width="2"/>', text(cx, cy + 4, str(n), "middle", fill="#ffffff", weight="bold"),
                 text(cx + 16, cy + 4, f"answer: {answer}")]
    svg("fig1-two-clocks.svg", 580, 306, "The same change on the valid-time and commit-time axes", body)


def fig_revisions():
    f32, sq8 = second_round("float32"), second_round("sq8")
    body = []
    pos = lambda left: {r: left + i * 78 for i, r in enumerate(REVISIONS)}
    # (a) recall
    left, top, bottom = 58, 66, 256
    xs, y = pos(left + 16), lambda v: bottom - v * (bottom - top)
    body += [text(left - 40, 18, "(a) Recall@10", weight="bold")]
    for v in (0, .25, .5, .75, 1):
        body += [line(left, y(v), left + 266, y(v)), text(left - 8, y(v) + 4, f"{v:g}", "end", fill=MUTED)]
    for rows, query, color in ((f32, "now, post-filter x10", AQUA), (sq8, "now", ORANGE), (f32, "now", BLUE)):
        body.append(series([(xs[r], y(median(rows[r, query, "new"], "recall_at_10"))) for r in REVISIONS if (r, query, "new") in rows], color))
    body.append(text(xs[50] + 6, y(median(f32[50, "now, post-filter x10", "new"], "recall_at_10")) - 10, "0.017", "middle"))
    body.append(legend(left - 40, 42, (("float32", BLUE, False), ("SQ8", ORANGE, False), ("float32, filtered afterwards", AQUA, False))))
    # (b) latency
    left = 398
    xs, y = pos(left + 16), log_scale(.2, 200, bottom, top)
    body += [text(left - 40, 18, "(b) Median latency (ms)", weight="bold")]
    for v in (.2, 1, 10, 100):
        body += [line(left, y(v), left + 266, y(v)), text(left - 8, y(v) + 4, f"{v:g}", "end", fill=MUTED)]
    for arm, color in (("walk", BLUE), ("scan", ORANGE), ("new", AQUA)):
        body.append(series([(xs[r], y(median(f32[r, "now", arm], "p50_ms"))) for r in REVISIONS], color, ring=arm == "new"))
    body.append(legend(left - 40, 42, (("Always walk", BLUE, False), ("Always scan", ORANGE, False), ("Chosen", AQUA, True))))
    for start in (58, 398):
        body += [text(x, bottom + 18, str(r), "middle", fill=MUTED) for r, x in pos(start + 16).items()]
        body.append(text(start + 133, bottom + 36, "Revisions per fact", "middle"))
    svg("fig2-revisions.svg", 680, 302, "Recall and latency for current facts as revisions accumulate", body)


def fig_tradeoff():
    ours = {r["revisions_per_fact"]: r["queries"] for r in load("2026-12-16-ec2-chronodb-index-float32.json")["runs"]}
    lib = {r["revisions_per_fact"]: r["engines"]["hnswlib"]["queries"] for r in load("2026-12-16-ec2-hnswlib-qdrant.json")["runs"]}
    body = [legend(18, 18, (("ChronoDB index", BLUE, False), ("hnswlib", ORANGE, False), ("hnswlib, current facts only", AQUA, False)))]
    width, top, bottom = 138, 62, 236
    for i, r in enumerate(REVISIONS):
        left = 48 + i * (width + 20)
        x = log_scale(.3, .0001, left, left + width - 6)
        y = log_scale(.01, 30, bottom, top)
        body.append(text(left, 48, f"{r} revision{'s' if r > 1 else ''}", weight="bold"))
        for v in (.01, .1, 1, 10):
            body.append(line(left, y(v), left + width, y(v)))
            if i == 0:
                body.append(text(left - 6, y(v) + 4, f"{v:g}", "end", fill=MUTED))
        for v in (.9, .99, .999):
            body += [line(x(1 - v), top, x(1 - v), bottom), text(x(1 - v), bottom + 16, f"{v:g}", "middle", size=10, fill=MUTED)]
        for rows, query, color in ((lib[r], "now, current only", AQUA), (lib[r], "now", ORANGE), (ours[r], "now, index only", BLUE)):
            points = [(x(max(1 - q["recall_at_10"], .0001)), y(q["p50_ms"])) for q in rows if q["name"] == query and q["ef_search"] != "exact"]
            if points:
                body.append(series(points, color))
    body += [text(48 + 2 * width + 30, bottom + 36, "Recall@10", "middle"),
             text(12, (top + bottom) / 2, "Median latency (ms)", "middle", extra=f'transform="rotate(-90 12 {(top + bottom) / 2})"')]
    svg("fig3-recall-latency.svg", 680, 280, "Recall against latency for current facts, ChronoDB and hnswlib", body)


# ---- Markdown to HTML -----------------------------------------------------------------------

def inline(s):
    codes = []

    def keep(m):
        codes.append(html.escape(m[1]))
        return f"\0{len(codes) - 1}\0"
    s = re.sub(r"`([^`]+)`", keep, s)
    s = re.sub(r"&(?!\w+;)", "&amp;", s)
    s = re.sub(r"<(?!/?sub>)", "&lt;", s)
    s = re.sub(r"!\[([^\]]*)\]\(([^)]+)\)", lambda m: '<img alt="{}" src="data:image/svg+xml;base64,{}">'.format(
        m[1], base64.b64encode((HERE / m[2]).read_bytes()).decode()), s)
    s = re.sub(r"\*\*(.+?)\*\*", r"<b>\1</b>", s)
    s = re.sub(r"\*(.+?)\*", r"<i>\1</i>", s)
    s = re.sub(r"(https?://[^\s<]+)", r'<a href="\1">\1</a>', s)
    s = re.sub(r"(?<![\w/])(\d{1,2}) (ms|GB|MB|s)\b", r"\1&nbsp;\2", s)
    s = re.sub(r"\b(hnswlib|Qdrant|ChronoDB)\b(?![^<]*>)", r"<span class=k>\1</span>", s)
    return re.sub(r"\0(\d+)\0", lambda m: f"<code>{codes[int(m[1])]}</code>", s)


def table(rows):
    cells = [[c.strip() for c in r.strip().strip("|").split("|")] for r in rows]
    right = [c.endswith(":") for c in cells[1]]
    row = lambda r, tag: "<tr>" + "".join(f'<{tag}{" class=n" if n else ""}>{inline(c)}</{tag}>' for c, n in zip(r, right)) + "</tr>"
    return f"<table><thead>{row(cells[0], 'th')}</thead><tbody>{''.join(row(r, 'td') for r in cells[2:])}</tbody></table>"


def to_html(md):
    parts = re.split(r"^(```\n.*?^```)$", md.strip(), flags=re.S | re.M)  # code blocks at odd places
    blocks = [b for n, part in enumerate(parts) for b in ([part] if n % 2 else re.split(r"\n{2,}", part)) if b.strip()]
    out, i = [], 0
    while i < len(blocks):
        b = blocks[i].strip("\n")
        following = blocks[i + 1] if i + 1 < len(blocks) else ""
        if b.startswith("```"):
            out.append("<pre>" + html.escape("\n".join(b.split("\n")[1:-1])) + "</pre>")
        elif b.startswith("# "):
            out.append(f"<header><h1>{inline(b[2:])}</h1>")
        elif b.startswith("## "):
            if b == "## Abstract":
                out.append("</header>")
            if b.startswith("## Appendix A"):  # the appendices are mostly tables: one full-width column
                out.append("<section class=wide>")
            out.append(f"<h2>{inline(b[3:])}</h2>")
        elif b.startswith("### "):
            out.append(f"<h3>{inline(b[4:])}</h3>")
        elif b.startswith("!["):
            out.append(f'<figure class="{"narrow" if "fig1" in b else "wide"}">{inline(b)}<figcaption>{inline(following.strip("*"))}</figcaption></figure>')
            i += 1
        elif b.startswith("**TABLE"):
            head, note = b.split("\n", 1)
            wide = following.split("\n")[0].count("|") > 6
            out.append(f'<figure class="{"wide" if wide else "narrow"}"><figcaption class=t>{inline(head.strip())}<br>{inline(note)}</figcaption>{table(following.split(chr(10)))}</figure>')
            i += 1
        elif b.startswith("|"):
            out.append(table(b.split("\n")))
        elif re.match(r"\d+\. ", b):
            out.append("<ol>" + "".join(f"<li>{inline(re.sub(r'^\d+[.] ', '', x))}</li>" for x in b.split("\n")) + "</ol>")
        elif b.startswith("- "):
            out.append("<ul>" + "".join(f"<li>{inline(x[2:])}</li>" for x in b.split("\n")) + "</ul>")
        elif re.match(r"\[\d+\] ", b):
            out.append(f"<p class=ref>{inline(b)}</p>")
        elif re.match(r"\*(R|dist)\*\(", b):
            out.append(f"<p class=eq>{inline(b)}</p>")
        else:
            out.append(f"<p>{inline(b)}</p>")
        i += 1
    return STYLE + "\n".join(out) + "</section>"


STYLE = """<!doctype html><html lang="en"><meta charset="utf-8"><meta name="author" content="Kranthi Davuluri"><title>ChronoDB: A Unified Engine for Temporal Graph–Vector Retrieval</title><style>
@page { size: letter; margin: 0.75in 0.65in 0.8in; @bottom-center { content: counter(page); font: 9pt "Times New Roman", serif; } }
body { font: 10pt/1.22 "Times New Roman", Times, serif; margin: 0; columns: 2; column-gap: 0.25in; text-align: justify; hyphens: auto; }
header, .wide { column-span: all; }
header { text-align: center; margin-bottom: 14pt; }
h1 { font-size: 21pt; font-weight: normal; line-height: 1.15; margin: 0 0 8pt; hyphens: none; }
header p { margin: 3pt 0; }
h2 { font-size: 10pt; font-weight: normal; font-variant: small-caps; text-align: center; margin: 11pt 0 4pt; break-after: avoid; hyphens: none; }
h3 { font-size: 10pt; font-weight: normal; font-style: italic; text-align: left; margin: 8pt 0 3pt; break-after: avoid; }
p { margin: 0 0 5pt; orphans: 2; widows: 2; }
ol, ul { margin: 0 0 5pt; padding-left: 15pt; } li { margin-bottom: 2pt; }
.eq { text-align: center; margin: 5pt 0 7pt; hyphens: none; }
figure { margin: 8pt 0 10pt; break-inside: avoid; }
figure img { width: 100%; display: block; }
.wide img { width: 88%; margin: 0 auto; }
figcaption { font-size: 8.5pt; line-height: 1.2; margin-top: 4pt; text-align: left; hyphens: none; }
figcaption.t { text-align: center; margin: 0 0 4pt; }
figcaption i { font-style: normal; }
table { break-inside: avoid; border-collapse: collapse; width: 100%; font-size: 8pt; line-height: 1.2; border-top: 1px solid #000; border-bottom: 1px solid #000; hyphens: none; text-align: left; }
th { font-weight: bold; border-bottom: 0.6px solid #000; } th, td { padding: 1.8pt 4pt; vertical-align: top; } .n { text-align: right; }
section .narrow table, section > table { width: auto; margin: 0 auto; }
figure.wide td, figure.wide th { white-space: nowrap; }
pre { font: 7.6pt/1.3 Menlo, Consolas, monospace; border-top: 0.6px solid #000; border-bottom: 0.6px solid #000; padding: 4pt 2pt; margin: 6pt 0 8pt; break-inside: avoid; text-align: left; }
code { font: 0.84em Menlo, Consolas, monospace; hyphens: none; overflow-wrap: anywhere; }
.ref { font-size: 8pt; line-height: 1.15; padding-left: 18pt; text-indent: -18pt; margin-bottom: 3pt; text-align: left; overflow-wrap: anywhere; }
.k { hyphens: none; } a { color: inherit; text-decoration: none; } sub { line-height: 0; font-size: 0.72em; }
</style>
"""


def chrome():
    candidates = [os.environ.get("CHROME"), "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"]
    candidates += [shutil.which(n) for n in ("google-chrome", "chromium", "chromium-browser")]
    return next((c for c in candidates if c and Path(c).exists()), None)


def main():
    fig_clocks()
    fig_revisions()
    fig_tradeoff()
    if "--figures" in sys.argv:
        return
    browser = chrome()
    if not browser:
        sys.exit("Chrome or Chromium not found: set CHROME to its path")
    with tempfile.TemporaryDirectory() as tmp:
        page = Path(tmp) / "paper.html"
        page.write_text(to_html(SOURCE.read_text()))
        subprocess.run([browser, "--headless", "--disable-gpu", "--no-pdf-header-footer", f"--user-data-dir={tmp}/profile",
                        f"--print-to-pdf={SOURCE.with_suffix('.pdf')}", page.as_uri()], check=True, timeout=120, stderr=subprocess.DEVNULL)


if __name__ == "__main__":
    main()
