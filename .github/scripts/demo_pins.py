"""Keep demo references aligned with the latest core changelog entry."""

import argparse
import re
from pathlib import Path

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--check", action="store_true")
args = parser.parse_args()
version = r"v\d+\.\d+\.\d+"
release = re.search(r"^## \[(" + version + r")[,\]]", Path("CHANGELOG.md").read_text(), re.M)
if not release:
    raise SystemExit("Missing core release in CHANGELOG.md")
latest = release.group(1)

stale = []
for name in (
    "README.md", "docs/overview.md", "docs/quickstart.md", "llms.txt",
    "docs/media/checkout.svg", "docs/media/src/checkout.py",
    "docs/playground/README.md", "docs/playground/index.html",
    "skills/flightrec/SKILL.md",
):
    path = Path(name)
    text = path.read_text()
    updated, count = re.subn(
        r"(?<=examples/demo@)" + version + r"|(?<=/tree/)" + version +
        r"(?=/examples/demo)|(?<=Core )" + version + r"(?= requires Go)",
        latest, text,
    )
    if count != (2 if name == "docs/playground/index.html" else 1):
        raise SystemExit(f"Unexpected version references in {name}")
    if updated != text:
        stale.append(name)
        if not args.check:
            path.write_text(updated)
if args.check and stale:
    raise SystemExit("Run make sync-demo to update " + ", ".join(stale))
