import argparse
import io
import json
from pathlib import Path

import resvg_py
from PIL import Image, ImageDraw

root = Path(__file__).resolve().parents[1]
parser = argparse.ArgumentParser(description='从统一图形生成各平台图标与电视横幅；需要 Pillow 和 resvg-py。')
parser.add_argument('--output', type=Path, default=root)
options = parser.parse_args()
output = options.output
background_svg = (root / 'scripts/brand_icon_bg.svg').read_text(encoding='utf-8')
foreground_svg = (root / 'scripts/brand_icon_fg.svg').read_text(encoding='utf-8')

def render(svg):
    png = resvg_py.svg_to_bytes(svg_string=svg, width=1024, height=1024)
    return Image.open(io.BytesIO(bytes(png))).convert('RGBA')

background = render(background_svg)
foreground = render(foreground_svg)
silhouette = render(foreground_svg.replace(' filter="url(#shadow)"', ''))
icon = background.copy()
icon.alpha_composite(foreground)
rounded = icon.copy()
corners = Image.new('L', (1024, 1024), 0)
ImageDraw.Draw(corners).rounded_rectangle((0, 0, 1023, 1023), radius=236, fill=255)
rounded.putalpha(corners)
icon = icon.convert('RGB')
# 自适应图标：108dp 画布内只保留标志本体，留出系统裁切安全区
adaptive_layer = round(1024 * 0.9)
adaptive_offset = (1536 - adaptive_layer) // 2
adaptive = Image.new('RGBA', (1536, 1536))
adaptive.alpha_composite(foreground.resize((adaptive_layer, adaptive_layer), Image.Resampling.LANCZOS),
                         (adaptive_offset, adaptive_offset))
mask = adaptive.getchannel('A')
monochrome = Image.new('RGBA', (1536, 1536), (0, 0, 0, 0))
monochrome.paste((0, 0, 0, 255), (0, 0), mask)
adaptive_background = background.resize((1536, 1536), Image.Resampling.LANCZOS)

def save(image, name):
    destination = output / name
    destination.parent.mkdir(parents=True, exist_ok=True)
    image.save(destination)

contents = json.loads((root / 'ios/Runner/Assets.xcassets/AppIcon.appiconset/Contents.json').read_text())
for entry in contents['images']:
    if 'filename' in entry:
        size = round(float(entry['size'].split('x')[0]) * float(entry['scale'].rstrip('x')))
        save(icon.resize((size, size), Image.Resampling.LANCZOS),
             'ios/Runner/Assets.xcassets/AppIcon.appiconset/' + entry['filename'])
save(rounded.resize((256, 256), Image.Resampling.LANCZOS), 'windows/runner/resources/app_icon.ico')
save(rounded.resize((512, 512), Image.Resampling.LANCZOS), 'linux/runner/resources/app_icon.png')
macos_canvas = Image.new('RGBA', (1024, 1024))
macos_badge = rounded.resize((824, 824), Image.Resampling.LANCZOS)
macos_canvas.paste(macos_badge, (100, 100), macos_badge)
macos_contents = json.loads((root / 'macos/Runner/Assets.xcassets/AppIcon.appiconset/Contents.json').read_text())
for entry in macos_contents['images']:
    if 'filename' in entry:
        size = round(float(entry['size'].split('x')[0]) * float(entry['scale'].rstrip('x')))
        save(macos_canvas.resize((size, size), Image.Resampling.LANCZOS),
             'macos/Runner/Assets.xcassets/AppIcon.appiconset/' + entry['filename'])
for density, scale in [('mdpi', 1), ('hdpi', 1.5), ('xhdpi', 2), ('xxhdpi', 3), ('xxxhdpi', 4)]:
    legacy = round(48 * scale)
    layer = round(108 * scale)
    save(rounded.resize((legacy, legacy), Image.Resampling.LANCZOS),
         f'android/app/src/main/res/mipmap-{density}/ic_launcher.png')
    save(adaptive_background.resize((layer, layer), Image.Resampling.LANCZOS),
         f'android/app/src/main/res/mipmap-{density}/ic_launcher_background.png')
    save(adaptive.resize((layer, layer), Image.Resampling.LANCZOS),
         f'android/app/src/main/res/mipmap-{density}/ic_launcher_foreground.png')
    save(monochrome.resize((layer, layer), Image.Resampling.LANCZOS),
         f'android/app/src/main/res/mipmap-{density}/ic_launcher_monochrome.png')
banner = Image.new('RGB', (640, 360), '#120C22')
badge = rounded.resize((220, 220), Image.Resampling.LANCZOS)
banner.paste(badge, (210, 70), badge)
save(banner, 'android/app/src/main/res/drawable-xhdpi/tv_banner.png')
