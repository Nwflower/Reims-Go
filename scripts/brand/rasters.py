"""Exports the PNG and ICO icons from the artwork in wordmark.py.

    python scripts/brand/rasters.py

Needs Pillow and Chrome or Edge; set CHROME to the browser if it is not found.

build/assets/logo.png feeds the Windows tray, which scales it to 32 px. It is
the 32 px drawing enlarged 8 times, so that scaling lands on whole pixels.
"""

import io
import os
import re
import shutil
import subprocess
import tempfile
from pathlib import Path

from PIL import Image

from wordmark import ROOT, SMALL_ICONS, icon, small_icon

BROWSERS = [
    os.environ.get("CHROME"),
    shutil.which("google-chrome"),
    shutil.which("chromium"),
    r"C:\Program Files\Google\Chrome\Application\chrome.exe",
    r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe",
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
]


def render(browser, svg, size):
    """Rasterises svg to a transparent size x size image."""
    svg = re.sub(r'width="\d+" height="\d+"', f'width="{size}" height="{size}"', svg, count=1)
    with tempfile.TemporaryDirectory(ignore_cleanup_errors=True) as tmp:
        page, shot = Path(tmp, "icon.html"), Path(tmp, "icon.png")
        page.write_text(f'<body style="margin:0">{svg}', encoding="utf-8")
        window = max(size, 600)  # browsers enforce a minimum window size
        subprocess.run([browser, "--headless", "--disable-gpu", "--hide-scrollbars", f"--user-data-dir={tmp}/profile",
                        "--force-device-scale-factor=1", "--default-background-color=00000000",
                        f"--window-size={window},{window}", f"--screenshot={shot}", page.as_uri()],
                       check=True, timeout=60, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        return Image.open(io.BytesIO(shot.read_bytes())).convert("RGBA").crop((0, 0, size, size))


def main():
    browser = next((b for b in BROWSERS if b and Path(b).is_file()), None)
    if browser is None:
        raise SystemExit("Chrome or Edge not found; set CHROME to its path")
    render(browser, icon(), 1024).save(ROOT / "build/appicon.png", optimize=True)
    render(browser, small_icon(32), 256).save(ROOT / "build/assets/logo.png", optimize=True)
    frames = [render(browser, small_icon(s), s) for s in SMALL_ICONS]
    frames += [render(browser, icon(), s) for s in (48, 64, 128, 256)]
    frames[-1].save(ROOT / "build/windows/icon.ico", sizes=[i.size for i in frames], append_images=frames[:-1])


if __name__ == "__main__":
    main()
