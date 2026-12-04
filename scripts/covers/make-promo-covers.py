#!/usr/bin/env python3
"""Render the promo covers (data/images/promo-<angle>.jpg) from promo-cover.html.

Needs Chrome/Chromium (CHROME=path, or on PATH) and ffmpeg (FFMPEG=path, or on PATH).
Run from the repo root:  python scripts/covers/make-promo-covers.py [angle-id ...]
To use a real screenshot instead, save it as 2400x1254 in data/images/ and list it in the angle's "images".
"""
import json, os, pathlib, shutil, subprocess, sys, tempfile, urllib.parse

ROOT = pathlib.Path(__file__).resolve().parents[2]
TEMPLATE = pathlib.Path(__file__).with_name("promo-cover.html")

# Cover text per angle: only things promo.json states as facts.
COVERS = {
    "utm-campaigns":   ("Which campaign actually worked?", "UTM tags and real-time click analytics", "utm", "For marketers"),
    "branded-domains": ("Short links on your own domain", "Branded links that keep your name in every share", "domain", "For marketers and agencies"),
    "expiring-links":  ("Links that end when the offer does", "Expiring and password-protected links", "expire", "For marketers"),
    "qr-print":        ("Find out if anyone scans your QR codes", "Dynamic QR for menus, flyers and packaging", "qr", "For small businesses"),
    "digital-vcard":   ("Your business card, as a link", "Digital vCards you share by link or QR code", "vcard", "For small businesses"),
    "link-safety":     ("Every destination checked first", "Malware screening with VirusTotal", "safety", "For everyone who clicks"),
    "bio-page":        ("One link for everything you make", "Bio pages for creators", "bio", "For creators"),
    "creator-socials": ("See which platform sends you people", "Referrer, device and location on every click", "socials", "For creators"),
    "why-i-built-it":  ("Why I built my own link platform", "Designed, built and run by one founder", "stack", "Building in public"),
}


def find(env, *names):
    for p in [os.environ.get(env)] + [shutil.which(n) for n in names]:
        if p and pathlib.Path(p).exists():
            return p
    for p in [r"C:\Program Files\Google\Chrome\Application\chrome.exe",
              r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe",
              "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"]:
        if env == "CHROME" and pathlib.Path(p).exists():
            return p
    sys.exit(f"{names[0]} not found: set {env}=path")


def main():
    chrome, ffmpeg = find("CHROME", "chromium", "google-chrome", "chrome"), find("FFMPEG", "ffmpeg")
    promo = json.loads((ROOT / "data/promo.json").read_text(encoding="utf-8"))
    ids = sys.argv[1:] or [a["id"] for a in promo["angles"]]
    with tempfile.TemporaryDirectory() as tmp:
        for aid in ids:
            if aid not in COVERS:
                sys.exit(f"no cover text for angle {aid!r}: add it to COVERS")
            headline, sub, art, tag = COVERS[aid]
            data = urllib.parse.quote(json.dumps({"headline": headline, "sub": sub, "art": art, "tag": tag}))
            png = pathlib.Path(tmp) / f"{aid}.png"
            subprocess.run([chrome, "--headless=new", "--disable-gpu", "--hide-scrollbars", "--force-device-scale-factor=1",
                            "--window-size=2400,1254", f"--screenshot={png}", TEMPLATE.as_uri() + "#" + data],
                           check=True, capture_output=True)
            out = ROOT / "data/images" / f"promo-{aid}.jpg"
            subprocess.run([ffmpeg, "-loglevel", "error", "-y", "-i", str(png), "-q:v", "2", str(out)], check=True)
            print("wrote", out.relative_to(ROOT))


if __name__ == "__main__":
    main()
