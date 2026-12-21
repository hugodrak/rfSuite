#!/usr/bin/env python3
"""Build web/icons/sprite.svg from an extracted @blueprintjs/icons tarball.

Treats the package as untrusted data: only reads the 16px path strings from
src/generated/16px/paths/<name>.ts via regex; nothing is executed.

Usage: python3 -I tools/build-icons.py <extracted-package-dir> web/icons/sprite.svg
"""
import re
import sys

ICONS = """airplane satellite ship mobile-video feed cell-tower headset cog moon
eye-open eye-off layers map locate geolocation search filter warning-sign error
cross chevron-left chevron-right chevron-up chevron-down signal-search pulse
offline globe-network path target tag menu-closed menu-open play stop
info-sign record timeline-line-chart anchor cargo-ship antenna flash map-marker
compass flag data-connection symbol-diamond lightning code-block
music volume-up volume-off volume-down step-forward step-backward fast-forward
fast-backward star star-empty refresh list-detail-view time pause
timeline-area-chart heat-grid lock unlock notifications history add trash
edit tick disable high-priority grid-view th-list globe download
mobile-phone zoom-to-fit key wrench
temperature tint cloud drive-time home shield dashboard""".split()

PATH_RE = re.compile(r'"([Mm][0-9A-Za-z .,\-]+)"')
SAFE = re.compile(r'^[MmLlHhVvCcSsQqTtAaZz0-9 .,\-]+$')


def main(pkg, out):
    parts = ['<svg xmlns="http://www.w3.org/2000/svg">',
             '<!-- Blueprint icons (c) Palantir Technologies, Apache-2.0. See LICENSE. -->']
    for name in ICONS:
        with open(f"{pkg}/src/generated/16px/paths/{name}.ts", encoding="utf-8") as f:
            src = f.read(1 << 16)
        paths = PATH_RE.findall(src)
        if not paths or not all(SAFE.match(p) for p in paths):
            sys.exit(f"bad path data for {name}")
        d = "".join(f'<path d="{p}"/>' for p in paths)
        parts.append(f'<symbol id="i-{name}" viewBox="0 0 16 16">{d}</symbol>')
    parts.append("</svg>")
    with open(out, "w", encoding="utf-8") as f:
        f.write("\n".join(parts) + "\n")
    print(f"wrote {len(ICONS)} icons to {out}")


if __name__ == "__main__":
    main(sys.argv[1], sys.argv[2])
