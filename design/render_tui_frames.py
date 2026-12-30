#!/usr/bin/env python3
"""Transcribe real curses frame JSON into PNGs using the captured color pairs.

The output is a character/color-pair rendering, not a photograph of a terminal.
Fonts, glyph fallback and default colors can differ in the user's SSH client.
"""

import argparse
import json
from pathlib import Path
import unicodedata

from PIL import Image, ImageDraw, ImageFont, PngImagePlugin


FONT = "/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc"
SYMBOL_FONT = "/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf"
EMOJI_FONT = "/usr/share/fonts/truetype/noto/NotoColorEmoji.ttf"


def clusters(value):
    result, regional = [], False
    for char in value:
        code = ord(char)
        attached = unicodedata.category(char) in {"Mn", "Me"} or 0x1F3FB <= code <= 0x1F3FF
        is_regional = 0x1F1E6 <= code <= 0x1F1FF
        if result and (attached or is_regional and regional):
            result[-1] += char
            regional = False
        else:
            result.append(char)
            regional = is_regional
    return result


def cluster_width(cluster):
    width = 0
    for char in cluster:
        code = ord(char)
        if unicodedata.category(char) in {"Mn", "Me", "Cf", "Cc"} or 0x1F3FB <= code <= 0x1F3FF:
            continue
        width += 2 if unicodedata.east_asian_width(char) in {"W", "F"} or 0x1F000 <= code <= 0x1FAFF else 1
    if "\ufe0f" in cluster or "\u20e3" in cluster:
        width = max(2, width)
    if len(cluster) == 2 and all(0x1F1E6 <= ord(char) <= 0x1F1FF for char in cluster):
        width = 2
    return width


def xterm_extended_color(number):
    """The SGR 38;5/48;5 palette; ncurses' color_content may alias >=16."""
    if 16 <= number <= 231:
        levels = (0, 95, 135, 175, 215, 255)
        cube = number - 16
        return levels[cube // 36], levels[(cube // 6) % 6], levels[cube % 6]
    if 232 <= number <= 255:
        value = 8 + (number - 232) * 10
        return value, value, value
    return None


def color(frame, number, foreground, xterm_palette):
    if xterm_palette:
        extended = xterm_extended_color(number)
        if extended is not None:
            return extended
    stored = frame["colors"].get(str(number))
    if stored is not None:
        return tuple(round(max(0, min(1000, component)) * 255 / 1000) for component in stored)
    # Terminal default colors cannot be queried through curses. Record this in
    # PNG metadata; explicitly configured theme pairs do not use this fallback.
    return (238, 238, 238) if foreground else (0, 0, 0)


def attributes(frame, value, masks, pair_number, xterm_palette):
    foreground, background = frame["pairs"].get(str(pair_number), [-1, -1])
    fg, bg = color(frame, foreground, True, xterm_palette), color(frame, background, False, xterm_palette)
    if value & (masks["reverse"] | masks["standout"]):
        fg, bg = bg, fg
    if value & masks["dim"]:
        fg = tuple(round(component * 0.7 + surface * 0.3) for component, surface in zip(fg, bg))
    return fg, bg


def emoji_tile(cluster, emoji_font, width, height):
    if emoji_font is None:
        return None
    tile = Image.new("RGBA", (320, 160))
    ImageDraw.Draw(tile).text((0, 0), cluster, font=emoji_font, embedded_color=True)
    bounds = tile.getbbox()
    if not bounds:
        return None
    tile = tile.crop(bounds)
    tile.thumbnail((width, height), getattr(Image, "Resampling", Image).LANCZOS)
    return tile


def symbol_cluster(cluster):
    return any(ord(char) > 127 and (unicodedata.east_asian_width(char) not in {"W", "F"}
                                   or 0x2190 <= ord(char) <= 0x2BFF) for char in cluster)


def render(frame, masks, font, symbol_font, emoji_font, font_size, xterm_palette):
    # A 22px grid uses 11x22 cells. The glyph font has a little internal padding,
    # so Chinese, Latin descenders and fallback symbols fit this terminal grid.
    cell_w, cell_h = round(font_size / 2), font_size
    im = Image.new("RGB", (frame["cols"] * cell_w, frame["rows"] * cell_h))
    drawing = ImageDraw.Draw(im)
    baseline = round(cell_h * 0.82)
    emoji_cache = {}
    try:
        braille_font = ImageFont.truetype('/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf',round(font_size*0.82))
    except OSError:
        braille_font = symbol_font
    # Paint backgrounds from actual inch() cells, including empty cells.
    for y, row in enumerate(frame["attributes"]):
        for x, value in enumerate(row):
            _, background = attributes(frame, value, masks, frame["pair_numbers"][y][x], xterm_palette)
            drawing.rectangle((x * cell_w, y * cell_h, (x + 1) * cell_w - 1,
                               (y + 1) * cell_h - 1), fill=background)
    for y, line in enumerate(frame["lines"]):
        x = 0
        for cluster in clusters(line):
            width = cluster_width(cluster)
            if x >= frame["cols"]:
                break
            value = frame["attributes"][y][x]
            foreground, _ = attributes(frame, value, masks, frame["pair_numbers"][y][x], xterm_palette)
            if cluster.strip():
                if any(0x1F000 <= ord(char) <= 0x1FAFF for char in cluster):
                    if cluster not in emoji_cache:
                        emoji_cache[cluster] = emoji_tile(cluster, emoji_font, max(width, 1) * cell_w,
                                                         cell_h - 2)
                    tile = emoji_cache[cluster]
                    if tile is not None:
                        im.paste(tile, (x * cell_w + (width * cell_w - tile.width) // 2,
                                       y * cell_h + (cell_h - tile.height) // 2), tile)
                        x += width
                        continue
                # All glyphs share a baseline, as they do in a terminal cell.
                selected_font = braille_font if any(0x2800 <= ord(char) <= 0x28FF for char in cluster) else symbol_font if symbol_cluster(cluster) else font
                position = (x * cell_w + max(0, (width * cell_w - selected_font.getlength(cluster)) / 2),
                            y * cell_h + baseline)
                drawing.text(position, cluster, font=selected_font, fill=foreground, anchor="ls",
                             stroke_width=0)
                if value & masks["bold"]:
                    drawing.text((position[0] + 0.35, position[1]), cluster, font=selected_font,
                                 fill=foreground, anchor="ls")
                if value & masks["underline"]:
                    underline_y = (y + 1) * cell_h - 4
                    drawing.line((x * cell_w, underline_y, (x + max(width, 1)) * cell_w - 1,
                                  underline_y), fill=foreground)
            x += width
    return im


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("frames", type=Path)
    parser.add_argument("--output-dir", type=Path, required=True)
    parser.add_argument("--font", default=FONT)
    parser.add_argument("--font-index", type=int, default=7)
    parser.add_argument("--font-size", type=int, default=22)
    parser.add_argument("--palette", choices=("auto", "xterm", "captured"), default="auto")
    parser.add_argument("--only", help="Comma-separated frame names")
    args = parser.parse_args()
    data = json.loads(args.frames.read_text(encoding="utf-8"))
    selected = set(args.only.split(",")) if args.only else None
    font = ImageFont.truetype(args.font, round(args.font_size * 0.91), index=args.font_index)
    symbol_font = ImageFont.truetype(SYMBOL_FONT, round(args.font_size * 0.82))
    try:
        emoji_font = ImageFont.truetype(EMOJI_FONT, 109)
    except OSError:
        emoji_font = None
    xterm_palette = args.palette == "xterm" or (args.palette == "auto" and
                    data.get('palette_mode') != 'stitch-rgb' and
                    ("256color" in data["term"] or data.get("color_count", 0) >= 256))
    palette_note = ("Standard xterm SGR 256-color cube/grays for indices 16..255; captured basic colors for 0..15. Raw ncurses color_content is retained in source JSON and can alias extended indices."
                    if xterm_palette else "Captured curses color_content values; terminal defaults assumed white/black.")
    font_note = ("Noto Sans Mono CJK SC plus DejaVu Sans Mono symbols; " +
                 ("Noto Color Emoji flags; " if emoji_font is not None else "emoji font unavailable; ") +
                 "fonts, emoji support and custom palettes may differ in the SSH client.")
    args.output_dir.mkdir(parents=True, exist_ok=True)
    outputs = []
    for frame in data["frames"]:
        if selected is not None and frame["name"] not in selected:
            continue
        im = render(frame, data["attribute_masks"], font, symbol_font, emoji_font, args.font_size, xterm_palette)
        path = args.output_dir / (frame["name"] + ".png")
        metadata = PngImagePlugin.PngInfo()
        metadata.add_text("Description", data["description"])
        metadata.add_text("Fixture origin", data["fixture_origin"])
        metadata.add_text("Fixture captured at", data.get("fixture_captured_at", ""))
        metadata.add_text("Terminal", data["term"])
        metadata.add_text("Rendering palette", palette_note)
        metadata.add_text("Rendering note", font_note)
        im.save(path, pnginfo=metadata)
        outputs.append({"frame": frame["name"], "path": str(path.resolve()),
                        "width": im.width, "height": im.height})
    manifest = {"description": data["description"], "fixture_origin": data["fixture_origin"],
                "captured_at": data["captured_at"], "source_frames": str(args.frames.resolve()),
                "font": font.getname(), "font_size": font.size,
                "symbol_font": symbol_font.getname(), "symbol_font_size": symbol_font.size,
                "emoji_font": emoji_font.getname() if emoji_font is not None else None,
                "cell_width": round(args.font_size / 2), "cell_height": args.font_size,
                "palette_note": palette_note, "font_note": font_note, "outputs": outputs}
    (args.output_dir / "preview-manifest.json").write_text(
        json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(outputs, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
