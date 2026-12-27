"""Generate a 16-second terminal replay from the pinned demo and the quickstart example."""

from html import escape
from pathlib import Path
import re
import subprocess

root = Path(__file__).resolve().parents[3]
command = "go run github.com/haawklabs/flightrec/examples/demo@v0.12.0"
data = subprocess.check_output(command.split(), text=True, cwd=root)
plain, kept = [int(x) for x in re.search(r"\((\d+) -> (\d+) lines\)", data).groups()]
assert "Failed trace check:   PASS" in data and (plain, kept) == (20010, 1200)
rate = 100 * (1 - kept / plain)
mint, ink, soft, coral = "#85f5cf", "#eff9f6", "#a5bbc3", "#ff9278"
out = ['''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1280 720" role="img" aria-labelledby="title desc">
<title id="title">Two checkouts, two logging decisions</title>
<desc id="desc">The successful checkout emits one summary. The failed checkout emits an error and three earlier records. The separate 1,000 request demo emits 1,200 lines instead of 20,010.</desc>
<rect width="1280" height="720" rx="26" fill="#0b222b"/>
<path stroke="#30505b" stroke-width="2" d="M0 94H1280M0 612H1280"/>
<circle cx="54" cy="47" r="10" fill="#ff7459"/>
<style>text{font-family:'DejaVu Sans Mono',monospace}.scene{animation-duration:16s;animation-iteration-count:infinite;animation-timing-function:linear}
@media(prefers-reduced-motion:reduce){.scene{animation:none!important;opacity:0}.summary{opacity:1}}</style>''']


def label(x, y, value, color=ink, size=30, bold=False):
    weight = ' font-weight="bold"' if bold else ''
    out.append(f'<text x="{x}" y="{y}" fill="{color}" font-size="{size}"{weight}>{escape(value)}</text>')


def start(at, end, final=False):
    name = f"s{len(out)}"
    points = {0: 0, 100: 0, at * 6.25: 0, (at + .15) * 6.25: 1,
              (end - .15) * 6.25: 1, end * 6.25: 0}
    keys = "".join(f"{t:.4f}%{{opacity:{v}}}" for t, v in sorted(points.items()))
    out.append(f'<style>@keyframes {name}{{{keys}}}</style>')
    out.append(f'<g class="scene{" summary" if final else ""}" style="animation-name:{name}">')


def stop():
    out.append("</g>")


label(83, 57, "flightrec", ink, 34, True)
label(860, 55, "Go  /  log/slog  /  HTTP", soft, 24)
label(48, 676, "$", mint, 29, True)
label(90, 676, command, ink, 27)
for at, end, code, color, rows in [
    (0, 4.5, "200 OK", mint, [("INFO", "request completed   ·   3 dropped")]),
    (4.5, 10.5, "502 BAD GATEWAY", coral, [
        ("ERROR", "payment provider timed out"),
        ("DEBUG", "loaded cart"),
        ("DEBUG", "reserved inventory"),
        ("INFO", "calling payment provider")])]:
    start(at, end)
    label(50, 169, "POST /checkout", ink, 43, True)
    label(760, 167, code, color, 42, True)
    label(50, 240, "OUTPUT   /   " + ("one summary" if at == 0 else "error first, then buffered history"), soft, 29)
    stop()
    for i, (level, message) in enumerate(rows):
        start(at + .65 + .65 * i, end)
        label(50, 320 + 69 * i, level, coral if level == "ERROR" else mint, 34, True)
        label(230, 320 + 69 * i, message, ink, 33)
        stop()
start(10.5, 16, True)
label(48, 164, "1,000 requests   /   1% failed   /   20 debug calls each", soft, 30)
for i, (name, count, color) in enumerate([("slog Debug", plain, soft), ("flightrec", kept, mint)]):
    y = 247 + i * 85
    label(50, y, name, ink, 32)
    out.append(f'<rect x="294" y="{y-25}" width="{630*count/plain:.1f}" height="25" fill="{color}" rx="6"/>')
    label(950, y, f"{count:,} lines", color, 31)
label(48, 460, f"{rate:.0f}% fewer lines", mint, 68, True)
label(50, 549, "PASS   trace-0100 kept all 20 steps and the error", ink, 32)
stop()
out.append("</svg>")
(root / "docs/media/checkout.svg").write_text("\n".join(out) + "\n")
