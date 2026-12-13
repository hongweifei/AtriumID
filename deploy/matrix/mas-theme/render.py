#!/usr/bin/env python3
"""Render Atrium's generated MAS theme assets from ATRIUM_BRAND_* values."""

import argparse
import base64
import html
import os
import pathlib
import shutil


def shade(value: str, factor: float) -> str:
    rgb = [int(value[index:index + 2], 16) for index in (1, 3, 5)]
    return "#" + "".join(
        "{:02x}".format(max(0, int(channel * (1 - factor)))) for channel in rgb
    )


def css_url(value: str) -> str:
    escaped = value.replace("\\", "\\\\").replace('"', '\\"')
    escaped = escaped.replace("\n", " ").replace("\r", " ")
    return 'url("' + escaped + '")'


def monogram_data_uri(brand: str, primary: str) -> str:
    initial = html.escape((brand.strip()[:1] or "A").upper())
    svg = (
        '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">'
        f'<rect width="64" height="64" rx="16" fill="{primary}"/>'
        '<text x="32" y="42" text-anchor="middle" '
        'font-family="system-ui,sans-serif" font-size="30" font-weight="700" '
        f'fill="white">{initial}</text></svg>'
    )
    return "data:image/svg+xml;base64," + base64.b64encode(svg.encode("utf-8")).decode("ascii")


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--theme-dir", required=True)
    parser.add_argument("--out-dir", required=True)
    args = parser.parse_args()

    brand = os.environ["BRAND_NAME"]
    primary = os.environ["BRAND_PRIMARY_COLOR"]
    logo_uri = os.environ.get("BRAND_LOGO_URI", "").strip()

    theme_dir = pathlib.Path(args.theme_dir)
    out_dir = pathlib.Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    base_css = (theme_dir / "mas-brand-base.css").read_text(encoding="utf-8")
    logo_css = css_url(logo_uri) if logo_uri else css_url(monogram_data_uri(brand, primary))
    config_css = (
        "\n:root {\n"
        f"  --atrium-primary: {primary};\n"
        f"  --atrium-primary-hover: {shade(primary, 0.14)};\n"
        f"  --atrium-primary-pressed: {shade(primary, 0.28)};\n"
        f"  --atrium-logo-image: {logo_css};\n"
        "}\n"
    )
    (out_dir / "mas-brand.css").write_text(base_css + config_css, encoding="utf-8")
    shutil.copyfile(theme_dir / "mas-brand.js", out_dir / "mas-brand.js")


if __name__ == "__main__":
    main()
