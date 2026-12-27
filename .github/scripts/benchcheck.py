"""Flag significant regressions in a two-file benchstat CSV report."""

import csv
import sys

unit = None
failed = False
compared = 0
for row in csv.reader(sys.stdin):
    if len(row) != 7:
        continue
    name, base, _, head, _, change, _ = row
    if not name:
        unit = base if change == "vs base" else None
        continue
    if name == "geomean" or unit not in ("sec/op", "B/op", "allocs/op"):
        continue
    compared += 1
    if change == "~" or not base or not head:
        continue
    before, after = float(base), float(head)
    # Shared runner timings vary. Only fail on an extra allocation per
    # operation in stable, single-threaded core request benchmarks.
    if unit == "allocs/op" and after - before >= 1 and name.startswith(
        ("FlightRec_BufferedAndDropped-", "FlightRec_TriggeredAndFlushed-")
    ):
        failed = True
        level = "error"
    elif after > before * 1.15:
        level = "warning"
    else:
        continue
    message = f"{name} {unit} increased from {base} to {head} ({change})"
    print(f"::{level}::" + message.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A"))

if not compared:
    sys.exit("No comparable benchmark samples in the benchstat report")
sys.exit(int(failed))
