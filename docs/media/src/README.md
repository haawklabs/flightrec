# Diagram and walkthrough sources

The diagrams and animations in `docs/media` are generated. Edit their sources here.

The Flightrec logos are standalone SVGs. [Light](../flightrec.svg) and [dark](../flightrec-dark.svg) use the same pilot with different lettering colors. The [offline playground](../../playground/index.html) embeds the first SVG group so it works as a single file. Keep that group in sync when editing the pilot.

- `kit.py`: shared style (dark grid, panels, pills, icons, flowing arrows). Animations are CSS only, so they play inside an `<img>` on GitHub.
- `diagrams.py`: the four architecture diagrams.
- `walkthrough.py`: the walkthrough, composed of scenes and the diagrams. `facts.json` holds the numbers shown in its "Tested Like Production" scene; each comes from [docs/benchmarks.md](../../benchmarks.md) or [docs/e2e-report.md](../../e2e-report.md).
- `render.mjs`: renders an SVG to a VP9 `.webm` by stepping its animations frame by frame in headless Chromium, or writes stills (`stills`) and the reduced-motion frame (`reduced`). It needs Node 22 or later (built-in `fetch` and `WebSocket`) and Playwright's Chromium and ffmpeg builds in `~/.cache/ms-playwright` (`npx playwright install chromium ffmpeg`), and no npm packages.

```bash
cd docs/media/src
python3 diagrams.py ..
python3 walkthrough.py ../walkthrough.svg facts.json
node render.mjs ../walkthrough.svg video /tmp/walkthrough.webm 24 106
```

The video is not committed, so it stays out of the module download: attach it to the latest GitHub release (`gh release upload <tag> /tmp/walkthrough.webm --clobber`) and update the link at the top of the README.

## Short checkout replay

Run `python3 docs/media/src/checkout.py` from the repository root. It checks the published Go demo before generating the terminal animation. The first two scenes abbreviate the three-step README checkout. The last scene shows the separate 20-step volume demo. The reduced-motion frame shows the totals.

For the 16-second video, from this directory run `node render.mjs ../checkout.svg video /tmp/checkout.webm 12 16`.
