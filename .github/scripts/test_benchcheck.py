"""Exercise the required benchstat comparisons using small CSV reports."""

import subprocess
import sys
from pathlib import Path

header = ",allocs/op,CI,allocs/op,CI,vs base,P\n"
buffered = "FlightRec_BufferedAndDropped,4,0%,4,0%,~,p=1\n"
triggered = "FlightRec_TriggeredAndFlushed-4,4,0%,4,0%,~,p=1\n"


def check(rows, expected):
    result = subprocess.run(
        [sys.executable, Path(__file__).with_name("benchcheck.py")],
        input=header + rows, text=True, capture_output=True,
    )
    assert result.returncode == expected, (rows, result.stdout, result.stderr)


check(buffered + triggered, 0)
check(buffered, 1)
check(triggered, 1)
check(buffered + triggered.replace("4,0%,~", "5,0%,+25%"), 1)
check(buffered.replace("4,0%,~", "5,0%,+25%") + triggered, 1)
