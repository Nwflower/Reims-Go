"""Draws the Reims-Go icon, wordmark, README banners and frontend wordmark data.

The icon is a geometric R whose counter is a window. The wordmark is monoline
lettering: one stroke width, round caps, built from circles, ellipses and
straight lines. Run from the repository root:

    python scripts/brand/wordmark.py
    python scripts/brand/rasters.py

This script needs only the standard library. It writes build/assets/logo.svg,
its copy frontend/public/logo.svg, .github/readme/banner-{light,dark}.svg and
frontend/src/components/wordmark.gen.ts. rasters.py exports the PNG and ICO
files, with the pixel-fitted small icons defined here.
"""

import math
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
X = 72.0  # x-height, outer edge to outer edge

INK = {"light": "#121a30", "dark": "#f5f7ff"}
MUTED = {"light": "#a3abc0", "dark": "#68728c"}
MARK = {"light": "#2462f5", "dark": "#3f78ff"}  # the R beside the wordmark
GO = {"light": "#2462f5", "dark": "#5a8bff"}  # the "Go" lettering
CORAL = "#ff6f91"
TILE, TILE_CORAL = MARK["light"], "#ff8aa5"  # coral reads darker on the blue tile

# The R on a 128 grid: stem, bowl and window counter, then the detached leg.
R_BODY = ("M26 14H82a24 24 0 0 1 24 24V58a24 24 0 0 1-24 24H46V108a6 6 0 0 1-6 6H26a6 6 0 0 1-6-6V20"
          "a6 6 0 0 1 6-6ZM51 36a5 5 0 0 0-5 5V55a5 5 0 0 0 5 5H77a5 5 0 0 0 5-5V41a5 5 0 0 0-5-5Z")
R_LEG = [(53, 89), (85, 89), (110, 114), (78, 114)]

# Small icons drawn on their own pixel grid: size -> (tile radius, body, leg).
SMALL_ICONS = {
    16: (3.5, "M4 3H10a2 2 0 0 1 2 2V7a2 2 0 0 1-2 2H6V13H4ZM6 5V7H10V5Z", "M7 10H10L13 13H10Z"),
    24: (5.5, "M5 4H15a3 3 0 0 1 3 3V11a3 3 0 0 1-3 3H8V20H5ZM8 7V11H15V7Z", "M9 15H14L19 20H14Z"),
    32: (7, "M7 6H21a4 4 0 0 1 4 4V15a4 4 0 0 1-4 4H11V26H7ZM11 10V15H21V10Z", "M13 20H19.5L25.5 26H19Z"),
}

PAD = 4  # margin around the wordmark frame

# Roles the frontend loader can paint with CSS classes.
TS_INK = {"ink": "ink", "muted": "dash", "go": "brand"}
PATH_ELEMENT = re.compile(r'^<path d="([^"]+)"$')
CIRCLE_ELEMENT = re.compile(r'^<circle cx="([^"]+)" cy="([^"]+)" r="([^"]+)"$')

STROKE = 16.0


def f(v):
    return ("%.2f" % v).rstrip("0").rstrip(".")


def arc(rx, ry, large, sweep, x, y):
    return f"A{f(rx)} {f(ry)} 0 {large} {sweep} {f(x)} {f(y)}"


class Geo:
    def __init__(self, w):
        self.W, self.H = w, w / 2
        self.TOP, self.BOT, self.MID = -X + w / 2, -w / 2, -X / 2
        self.R = (X - w) / 2


# Glyphs take the geometry and the left outer edge x, and return
# (outer width, [(role, svg element without paint)]). Roles pick the paint.


def g_R(g, x):
    s, top, mid, r = x + g.H, -92, -44, 24
    return 69, [("ink", f'<path d="M{f(s)} {f(g.BOT)}V{top}H{f(s + 27)}{arc(r, r, 0, 1, s + 27, mid)}H{f(s)}'
                        f'M{f(s + 26)} {mid}L{f(s + 53)} {f(g.BOT)}"')]


def g_e(g, x):
    c, a = x + g.H + g.R, math.radians(42)
    ex, ey = c + g.R * math.cos(a), g.MID + g.R * math.sin(a)
    return 2 * g.R + g.W, [("ink", f'<path d="M{f(c - g.R)} {f(g.MID)}H{f(c + g.R)}{arc(g.R, g.R, 1, 0, ex, ey)}"')]


def g_i(g, x):
    s = x + g.H
    return g.W, [("ink", f'<path d="M{f(s)} {f(g.TOP)}V{f(g.BOT)}"'),
                 ("dot", f'<circle cx="{f(s)}" cy="-91" r="10"')]


def g_m(g, x):
    s, rx, ry = x + g.H, 22, g.MID - g.TOP
    return 4 * rx + g.W, [("ink", f'<path d="M{f(s)} {f(g.BOT)}V{f(g.MID)}{arc(rx, ry, 0, 1, s + 2 * rx, g.MID)}V{f(g.BOT)}'
                                  f'M{f(s + 2 * rx)} {f(g.MID)}{arc(rx, ry, 0, 1, s + 4 * rx, g.MID)}V{f(g.BOT)}"')]


def g_s(g, x):
    rx, ry = 21, (g.BOT - g.TOP) / 4
    c, up, lo, a = x + g.H + rx, g.TOP + ry, g.BOT - ry, math.radians(38)
    sx, sy = c + rx * math.cos(a), up - ry * math.sin(a)
    tx, ty = c - rx * math.cos(a), lo + ry * math.sin(a)
    return 2 * rx + g.W, [("ink", f'<path d="M{f(sx)} {f(sy)}{arc(rx, ry, 0, 0, c - rx, up)}{arc(rx, ry, 0, 0, c, g.MID)}'
                                  f'{arc(rx, ry, 0, 1, c + rx, lo)}{arc(rx, ry, 0, 1, tx, ty)}"')]


def g_dash(g, x):
    return 18 + g.W, [("muted", f'<path d="M{f(x + g.H)} {f(g.MID)}H{f(x + g.H + 18)}"')]


def g_G(g, x):
    c = x + g.H + 39
    return 78 + g.W, [("go", f'<path d="M{f(c + 30)} -78.5{arc(39, 42, 1, 0, c + 39, -46)}H{f(c + 8)}"')]


def g_o(g, x):
    c = x + g.H + g.R
    return 2 * g.R + g.W, [("go", f'<path d="M{f(c + g.R)} {f(g.MID)}{arc(g.R, g.R, 1, 1, c + g.R, g.MID - 0.01)}"')]


def wordmark(theme):
    """Lays the wordmark out on the baseline y=0.

    Returns a dict with the painted svg body, the total width, the ascent and
    the unpainted (role, element) strokes in pen order.
    """
    g = Geo(STROKE)
    seq = [(g_R, 7.5), (g_e, 11), (g_i, 11), (g_m, 11), (g_s, 16), (g_dash, 18), (g_G, 9.5), (g_o, 0)]
    paint = {
        "ink": f'stroke="{INK[theme]}"',
        "muted": f'stroke="{MUTED[theme]}"',
        "dot": f'fill="{CORAL}"',
        "go": f'stroke="{GO[theme]}"',
    }
    out, strokes, x = [], [], 0.0
    for draw, gap in seq:
        width, parts = draw(g, x)
        strokes += parts
        out += [f"{el} {paint[role]}/>" for role, el in parts]
        x += width + gap
    body = (f'<g fill="none" stroke-width="{f(g.W)}" stroke-linecap="round" '
            f'stroke-linejoin="round">{"".join(out)}</g>')
    return dict(body=body, width=x, ascent=101, strokes=strokes)


def rounded(points, r):
    """A closed polygon path with its corners eased by r."""
    out = ""
    for i, p in enumerate(points):
        ends = []
        for q in (points[i - 1], points[(i + 1) % len(points)]):
            k = r / math.dist(p, q)
            ends.append((p[0] + (q[0] - p[0]) * k, p[1] + (q[1] - p[1]) * k))
        (ax, ay), (bx, by) = ends
        out += f'{"L" if out else "M"}{f(ax)} {f(ay)}Q{p[0]} {p[1]} {f(bx)} {f(by)}'
    return out + "Z"


def mark(body, leg):
    return (f'<path fill="{body}" fill-rule="evenodd" d="{R_BODY}"/>'
            f'<path fill="{leg}" d="{rounded(R_LEG, 4)}"/>')


def icon():
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1024 1024" width="1024" height="1024" '
            f'role="img" aria-label="Reims-Go"><rect x="64" y="64" width="896" height="896" rx="204" fill="{TILE}"/>'
            f'<g transform="translate(138.25 140.8) scale(5.75 5.8)">{mark("#fff", TILE_CORAL)}</g></svg>\n')


def small_icon(size):
    rx, body, leg = SMALL_ICONS[size]
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {size} {size}" width="{size}" height="{size}">'
            f'<rect width="{size}" height="{size}" rx="{rx}" fill="{TILE}"/>'
            f'<path fill="#fff" fill-rule="evenodd" d="{body}"/><path fill="{TILE_CORAL}" d="{leg}"/></svg>\n')


def banner(theme):
    wm = wordmark(theme)
    left, height = 174, 140
    w = left + wm["width"] + 16
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {f(w)} {height}" width="{f(w)}" '
            f'height="{height}" role="img" aria-label="Reims-Go">'
            f'<g transform="translate(-8 -4.9) scale(1.17)">{mark(MARK[theme], CORAL)}</g>'
            f'<g transform="translate({left} 120)">{wm["body"]}</g></svg>\n')


def ts_strokes(strokes):
    """Turns the unpainted (role, element) strokes into TypeScript literals."""
    lines = []
    for role, el in strokes:
        circle = CIRCLE_ELEMENT.match(el)
        if circle:
            cx, cy, r = circle.groups()
            lines.append(f"  {{ kind: 'dot', cx: {cx}, cy: {cy}, r: {r} }},")
            continue
        path = PATH_ELEMENT.match(el)
        if path is None or role not in TS_INK:
            raise ValueError(f"the frontend loader cannot paint stroke {el!r} with role {role!r}")
        lines.append(f"  {{ kind: 'path', ink: '{TS_INK[role]}', d: '{path.group(1)}' }},")
    return "\n".join(lines)


def ts_module():
    """Writes the geometry the frontend WordmarkLoader animates.

    The loader paints strokes with CSS classes, so it needs the geometry only.
    """
    wm = wordmark("light")
    width, height = wm["width"] + 2 * PAD, wm["ascent"] + 2 * PAD
    return (
        "// Code generated by scripts/brand/wordmark.py; DO NOT EDIT.\n"
        "// Run \"python scripts/brand/wordmark.py\" after changing the wordmark.\n"
        "\n"
        "export type WordmarkInk = 'ink' | 'dash' | 'brand'\n"
        "\n"
        "export type WordmarkStroke =\n"
        "  | { kind: 'path'; ink: WordmarkInk; d: string }\n"
        "  | { kind: 'dot'; cx: number; cy: number; r: number }\n"
        "\n"
        "/** viewBox of the wordmark, in generator units. */\n"
        f"export const WORDMARK_VIEWBOX = {{ width: {f(width)}, height: {f(height)} }}\n"
        "\n"
        "/** Translation that puts the generator's baseline frame into the viewBox. */\n"
        f"export const WORDMARK_ORIGIN = {{ x: {PAD}, y: {f(PAD + wm['ascent'])} }}\n"
        "\n"
        f"export const WORDMARK_STROKE_WIDTH = {f(STROKE)}\n"
        "\n"
        "/** Strokes in pen order, in the generator's baseline frame. */\n"
        "export const WORDMARK_STROKES: WordmarkStroke[] = [\n"
        f"{ts_strokes(wm['strokes'])}\n"
        "]\n"
    )


def main():
    (ROOT / "build/assets/logo.svg").write_text(icon(), encoding="utf-8")
    # Text outputs use the platform line endings so a rerun leaves the working
    # tree clean under core.autocrlf=true as well as on Linux.
    for theme in ("light", "dark"):
        (ROOT / f".github/readme/banner-{theme}.svg").write_text(banner(theme), encoding="utf-8")
    (ROOT / "frontend/src/components/wordmark.gen.ts").write_text(ts_module(), encoding="utf-8")
    # The frontend serves the icon from public/, so keep that copy byte-identical.
    (ROOT / "frontend/public/logo.svg").write_bytes((ROOT / "build/assets/logo.svg").read_bytes())


if __name__ == "__main__":
    main()
