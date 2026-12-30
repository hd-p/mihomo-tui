"""Render terminal cells with real regular/bold fonts and a stated cell profile."""
import json
import sys
from pathlib import Path
from PIL import Image, ImageDraw, ImageFont, PngImagePlugin

ROOT = Path(__file__).resolve().parent
sys.path.insert(0, str(ROOT.parent))
from render_tui_frames import attributes, clusters, cluster_width

CELL_W, CELL_H, BASELINE = 18, 44, 34
LATIN = '/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf'
LATIN_BOLD = '/usr/share/fonts/truetype/dejavu/DejaVuSansMono-Bold.ttf'
CJK = '/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc'
CJK_BOLD = '/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc'


def fonts():
    return {
        'latin': ImageFont.truetype(LATIN, 30),
        'latin_bold': ImageFont.truetype(LATIN_BOLD, 30),
        'cjk': ImageFont.truetype(CJK, 30, index=7),
        'cjk_bold': ImageFont.truetype(CJK_BOLD, 30, index=7),
        'braille': ImageFont.truetype('/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf', 24),
    }


def draw_cell_line(d, x, y, char, color):
    """Keep terminal border strokes continuous across the chosen cell height."""
    left, top = x * CELL_W, y * CELL_H
    right, bottom = left + CELL_W, top + CELL_H
    cx, cy, radius = left + CELL_W // 2, top + CELL_H // 2, 5
    if char == '─':
        d.line((left, cy, right, cy), fill=color, width=2)
    elif char == '│':
        d.line((cx, top, cx, bottom), fill=color, width=2)
    elif char == '▎':
        d.rectangle((left + 1, top, left + 3, bottom - 1), fill=color)
    else:
        if char == '╭':
            d.arc((cx, cy, cx + radius*2, cy + radius*2), 180, 270, fill=color, width=2)
            d.line((cx + radius, cy, right, cy), fill=color, width=2)
            d.line((cx, cy + radius, cx, bottom), fill=color, width=2)
        elif char == '╮':
            d.arc((cx - radius*2, cy, cx, cy + radius*2), 270, 360, fill=color, width=2)
            d.line((left, cy, cx - radius, cy), fill=color, width=2)
            d.line((cx, cy + radius, cx, bottom), fill=color, width=2)
        elif char == '╰':
            d.arc((cx, cy - radius*2, cx + radius*2, cy), 90, 180, fill=color, width=2)
            d.line((cx, top, cx, cy - radius), fill=color, width=2)
            d.line((cx + radius, cy, right, cy), fill=color, width=2)
        elif char == '╯':
            d.arc((cx - radius*2, cy - radius*2, cx, cy), 0, 90, fill=color, width=2)
            d.line((cx, top, cx, cy - radius), fill=color, width=2)
            d.line((left, cy, cx - radius, cy), fill=color, width=2)


def render(frame, masks):
    family = fonts()
    im = Image.new('RGB', (frame['cols'] * CELL_W, frame['rows'] * CELL_H))
    d = ImageDraw.Draw(im)
    for y, row in enumerate(frame['attributes']):
        for x, attr in enumerate(row):
            _, bg = attributes(frame, attr, masks, frame['pair_numbers'][y][x], False)
            d.rectangle((x * CELL_W, y * CELL_H,
                         (x + 1) * CELL_W - 1, (y + 1) * CELL_H - 1), fill=bg)
    for y, line in enumerate(frame['lines']):
        x = 0
        for cluster in clusters(line):
            width = cluster_width(cluster)
            if cluster.strip():
                attr = frame['attributes'][y][x]
                fg, _ = attributes(frame, attr, masks, frame['pair_numbers'][y][x], False)
                if cluster in {'─', '│', '╭', '╮', '╰', '╯', '▎'}:
                    draw_cell_line(d, x, y, cluster, fg)
                    x += width
                    continue
                bold = bool(attr & masks['bold'])
                braille = any(0x2800 <= ord(c) <= 0x28FF for c in cluster)
                key = 'braille' if braille else ('cjk' if width >= 2 else 'latin')
                if bold and not braille:
                    key += '_bold'
                font = family[key]
                dx = (width * CELL_W - font.getlength(cluster)) / 2
                d.text((x * CELL_W + dx, y * CELL_H + BASELINE), cluster,
                       font=font, fill=fg, anchor='ls')
            x += width
    return im


if __name__ == '__main__':
    source = ROOT / 'frames.json'
    data = json.loads(source.read_text())
    out = ROOT / 'previews'
    out.mkdir(exist_ok=True)
    outputs = []
    for frame in data['frames']:
        im = render(frame, data['attribute_masks'])
        path = out / f"{frame['name']}.png"
        meta = PngImagePlugin.PngInfo()
        meta.add_text('Description', data['description'])
        meta.add_text('Font profile', 'DejaVu Sans Mono 30px regular/bold; Noto Sans Mono CJK SC 30px regular/bold; 18x44 cell; baseline 34')
        im.save(path, pnginfo=meta)
        outputs.append({'frame': frame['name'], 'path': str(path.relative_to(ROOT)),
                        'width': im.width, 'height': im.height})
    manifest = {'cell_width': CELL_W, 'cell_height': CELL_H, 'baseline': BASELINE,
                'fonts': {key: {'family': list(font.getname()), 'size': font.size}
                          for key, font in fonts().items()},
                'bold_uses_distinct_font_files': True, 'outputs': outputs}
    (out / 'preview-manifest.json').write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + '\n')
    print(json.dumps(outputs, ensure_ascii=False, indent=2))
