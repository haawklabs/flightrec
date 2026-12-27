"""Flag significant regressions in a two-file benchstat CSV report."""

import csv
import re
import sys

unit = None
failed = False
required = {"FlightRec_BufferedAndDropped", "FlightRec_TriggeredAndFlushed"}
missing = required.copy()
for row in csv.reader(sys.stdin):
    if len(row) != 7:
        continue
    name, base, _, head, _, change, _ = row
    if not name:
        unit = base if change == "vs base" else None
        continue
    if name == "geomean" or unit not in ("sec/op", "B/op", "allocs/op"):
        continue
    if not base or not head or not change:
        continue
    benchmark = re.sub(r"-[0-9]+$", "", name)
    if unit == "allocs/op":
        missing.discard(benchmark)
    if change == "~":
        continue
    before, after = float(base), float(head)
    # Shared runner timings vary. Only fail on an extra allocation per
    # operation in stable, single-threaded core request benchmarks.
    if unit == "allocs/op" and benchmark in required and after - before >= 1:
        failed = True
        level = "error"
    elif after > before * 1.15:
        level = "warning"
    else:
        continue
    message = f"{name} {unit} increased from {base} to {head} ({change})"
    print(f"::{level}::" + message.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A"))

if missing:
    sys.exit("Missing allocs/op comparisons for " + ", ".join(sorted(missing)))
sys.exit(int(failed))
