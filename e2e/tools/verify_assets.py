#!/usr/bin/env python3
"""verify_assets.py — E2E 媒体固定资产规格自检（仅 Python 标准库，只查规格不查许可）。

权威源：GC29 / GC39 / GC47 / PR6 / PR7；像素上限来自 product-svc maxImagePixels 代码常量。
用法：python3 e2e/tools/verify_assets.py e2e/testdata/media
退出 0 = 全部规格成立；退出 1 = 任一违规（逐项打印）。

分层校验：
  正向图片：魔数落 MIME 白名单(jpeg/png/webp)、bytes<=10MB、像素 w*h<=40_000_000；
            detail 正向精确 w*5==h*2 且 w>=1200。
  正向 PDF：%PDF- 魔数、bytes<=20MB（bl 仅 PDF）。
  负向：存在且确为预期违规形态（detail-bad-ratio 非 2:5、detail-bad-width 2:5 但宽<1200、
        mime-mismatch.jpg 非合法图片字节、qc-bad.pdf/bl-bad.pdf 非 %PDF-），不被正向规则误杀。
  运行时生成项（oversize-*）不得入库；整目录 <=30MB。
"""
from __future__ import annotations

import struct
import sys
from pathlib import Path

MAX_IMAGE_BYTES = 10 * 1024 * 1024
MAX_PDF_BYTES = 20 * 1024 * 1024
MAX_IMAGE_PIXELS = 40_000_000
MAX_DIR_BYTES = 30 * 1024 * 1024

# 正向图片：name -> (期望魔数类型, 是否 detail 2:5 约束)
POSITIVE_IMAGES = {
    "gallery-ok-1.jpg": ("jpeg", False),
    "gallery-ok-2.jpg": ("jpeg", False),
    "gallery-ok-3.png": ("png", False),
    "detail-ok-1.jpg": ("jpeg", True),
    "promo-ok-1.jpg": ("jpeg", False),
    "qc-ok-1.jpg": ("jpeg", False),
}
POSITIVE_PDFS = {"bl-ok-1.pdf"}
# 负向：name -> 违规形态
NEGATIVES = {
    "detail-bad-ratio.jpg": "not_2_5",
    "detail-bad-width.jpg": "2_5_narrow",
    "mime-mismatch.jpg": "not_image",
    "qc-bad.pdf": "not_pdf",
    "bl-bad.pdf": "not_pdf",
}
RUNTIME_GENERATED = ["oversize-11mb.jpg"]


def sniff(data: bytes) -> str | None:
    """返回图片魔数类型 jpeg/png/webp，非图片返回 None。"""
    if data[:3] == b"\xff\xd8\xff":
        return "jpeg"
    if data[:8] == b"\x89PNG\r\n\x1a\n":
        return "png"
    if data[:4] == b"RIFF" and data[8:12] == b"WEBP":
        return "webp"
    return None


def jpeg_size(data: bytes) -> tuple[int, int] | None:
    """扫描 JPEG SOF 段取 (width, height)。"""
    i = 2
    n = len(data)
    while i + 9 < n:
        if data[i] != 0xFF:
            i += 1
            continue
        marker = data[i + 1]
        if marker in (0xD8, 0xD9) or 0xD0 <= marker <= 0xD7 or marker == 0x01:
            i += 2
            continue
        if i + 4 > n:
            break
        seglen = struct.unpack(">H", data[i + 2:i + 4])[0]
        if marker in (0xC0, 0xC1, 0xC2, 0xC3, 0xC5, 0xC6, 0xC7, 0xC9, 0xCA, 0xCB, 0xCD, 0xCE, 0xCF):
            if i + 9 > n:
                return None
            h = struct.unpack(">H", data[i + 5:i + 7])[0]
            w = struct.unpack(">H", data[i + 7:i + 9])[0]
            return w, h
        i += 2 + seglen
    return None


def png_size(data: bytes) -> tuple[int, int] | None:
    if len(data) < 24 or data[12:16] != b"IHDR":
        return None
    w, h = struct.unpack(">II", data[16:24])
    return w, h


def webp_size(data: bytes) -> tuple[int, int] | None:
    if len(data) < 30:
        return None
    fourcc = data[12:16]
    if fourcc == b"VP8 ":
        # lossy: frame header at 23, dimensions at 26..29 (14-bit LE)
        if data[23:26] != b"\x9d\x01\x2a":
            return None
        w = struct.unpack("<H", data[26:28])[0] & 0x3FFF
        h = struct.unpack("<H", data[28:30])[0] & 0x3FFF
        return w, h
    if fourcc == b"VP8L":
        b = data[21:25]
        bits = int.from_bytes(b, "little")
        w = (bits & 0x3FFF) + 1
        h = ((bits >> 14) & 0x3FFF) + 1
        return w, h
    if fourcc == b"VP8X":
        w = int.from_bytes(data[24:27], "little") + 1
        h = int.from_bytes(data[27:30], "little") + 1
        return w, h
    return None


def image_size(data: bytes, kind: str) -> tuple[int, int] | None:
    return {"jpeg": jpeg_size, "png": png_size, "webp": webp_size}[kind](data)


def is_pdf(data: bytes) -> bool:
    return data[:5] == b"%PDF-"


def main(argv: list[str]) -> int:
    if len(argv) != 2:
        print(__doc__)
        return 2
    root = Path(argv[1])
    if not root.is_dir():
        print(f"媒体目录不存在: {root}")
        return 1
    errors: list[str] = []

    def err(msg: str) -> None:
        errors.append(msg)

    # 整目录大小
    total = sum(f.stat().st_size for f in root.rglob("*") if f.is_file())
    if total > MAX_DIR_BYTES:
        err(f"整目录 {total} bytes > {MAX_DIR_BYTES}")

    # 运行时生成项不得入库
    for name in RUNTIME_GENERATED:
        if (root / name).exists():
            err(f"运行时生成项 {name} 不应入库")
    for f in root.glob("oversize-*"):
        err(f"运行时生成项 {f.name} 不应入库")

    # 正向图片
    for name, (kind, is_detail) in POSITIVE_IMAGES.items():
        f = root / name
        if not f.exists():
            err(f"缺正向资产 {name}")
            continue
        data = f.read_bytes()
        if len(data) > MAX_IMAGE_BYTES:
            err(f"{name} bytes {len(data)} > {MAX_IMAGE_BYTES}")
        actual = sniff(data)
        if actual != kind:
            err(f"{name} 魔数 {actual} != 期望 {kind}")
            continue
        size = image_size(data, kind)
        if size is None:
            err(f"{name} 无法解析尺寸")
            continue
        w, h = size
        if w * h > MAX_IMAGE_PIXELS:
            err(f"{name} 像素 {w*h} > {MAX_IMAGE_PIXELS}")
        if is_detail:
            if w * 5 != h * 2 or w < 1200:
                err(f"detail 正向 {name} 须 2:5 且宽>=1200，实得 {w}x{h}")

    # 正向 PDF
    for name in POSITIVE_PDFS:
        f = root / name
        if not f.exists():
            err(f"缺正向 PDF {name}")
            continue
        data = f.read_bytes()
        if not is_pdf(data):
            err(f"{name} 非 %PDF- 魔数")
        if len(data) > MAX_PDF_BYTES:
            err(f"{name} bytes {len(data)} > {MAX_PDF_BYTES}")

    # 负向：存在且确为预期违规形态
    for name, form in NEGATIVES.items():
        f = root / name
        if not f.exists():
            err(f"缺负向资产 {name}")
            continue
        data = f.read_bytes()
        if form == "not_image":
            if sniff(data) is not None:
                err(f"负向 {name} 应为非图片字节，实为合法图片")
        elif form == "not_pdf":
            if is_pdf(data):
                err(f"负向 {name} 应为非 PDF（MIME 不匹配），实为合法 PDF")
        elif form in ("not_2_5", "2_5_narrow"):
            kind = sniff(data)
            if kind is None:
                err(f"负向 {name} 应为合法图片（仅比例/宽度违规），魔数非法")
                continue
            size = image_size(data, kind)
            if size is None:
                err(f"负向 {name} 无法解析尺寸")
                continue
            w, h = size
            if form == "not_2_5" and w * 5 == h * 2:
                err(f"负向 {name} 应非 2:5，实得 {w}x{h}")
            if form == "2_5_narrow" and (w * 5 != h * 2 or w >= 1200):
                err(f"负向 {name} 应 2:5 且宽<1200，实得 {w}x{h}")

    if errors:
        print("verify_assets: FAIL")
        for e in errors:
            print(f"  - {e}")
        return 1
    n_pos = len(POSITIVE_IMAGES) + len(POSITIVE_PDFS)
    print(f"verify_assets: OK（{n_pos} 正向 + {len(NEGATIVES)} 负向规格成立，整目录 {total} bytes，无运行时生成项）")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
