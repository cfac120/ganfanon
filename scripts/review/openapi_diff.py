#!/usr/bin/env python3
"""openapi_diff.py — §九 端点总表与聚合 OpenAPI 的双向机械校验（只读）。

用法：
    python3 scripts/review/openapi_diff.py docs/api/openapi.json

判据（plan 组件 08 / DoD 2）：
  * 解析 requirements.md §9.1–§9.6 的 method + path，与 OpenAPI 的 paths 做双向差集；
  * 无缺失、无额外、无重复；任一差异逐项打印并以退出码 1 结束；
  * 排除项：不经 gateway 的 GET /ws/chat；§9.6 六个仅 HTML 的外壳页
    （/ /login /register /cart /admin /supplier）；/static/vendor/* 与 /static/app/*
    两行（静态文件无 OpenAPI 表示）；通配行 "* /api/v1/**"；
  * `{service}` 行按五服务白名单展开；一格多路径逐个拆分。

本脚本不修改任何文件，与 doclint.py 同目录、同为机械门禁。
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]
REQUIREMENTS = REPO_ROOT / "docs" / "superpowers" / "requirements.md"

DEAD_LETTER_SERVICES = ("order-svc", "user-svc", "sourcing-svc", "product-svc", "notify-svc")

# 仅 HTML 的外壳页与静态资源行：无 OpenAPI 表示（docs.go 不声明）。
EXCLUDED_PATHS = {
    "/", "/login", "/register", "/cart", "/admin", "/supplier",
    "/static/vendor/*", "/static/app/*",
}
# 不经 gateway（N1 / DP1b：Ingress 直连 notify-svc）。
EXCLUDED_OPERATIONS = {("GET", "/ws/chat")}

SECTION_RE = re.compile(r"^### 9\.[1-6]\b")
NEXT_HEAD_RE = re.compile(r"^(## |### )")
BACKTICK_RE = re.compile(r"`([^`]+)`")
HTTP_METHODS = {"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"}


def split_row(line: str) -> list[str]:
    """按未转义的 | 切分表格行（备注列含 \\| 转义竖线）。"""
    cells: list[str] = []
    buf: list[str] = []
    escaped = False
    for ch in line.removeprefix("|"):
        if escaped:
            buf.append(ch)
            escaped = False
        elif ch == "\\":
            escaped = True
        elif ch == "|":
            cells.append("".join(buf))
            buf = []
        else:
            buf.append(ch)
    cells.append("".join(buf))
    return cells


def parse_section9() -> set[tuple[str, str]]:
    if not REQUIREMENTS.is_file():
        raise SystemExit(f"权威源缺失: {REQUIREMENTS}")
    ops: set[tuple[str, str]] = set()
    in_section = False
    for line in REQUIREMENTS.read_text(encoding="utf-8").splitlines():
        if SECTION_RE.match(line):
            in_section = True
            continue
        if in_section and NEXT_HEAD_RE.match(line):
            in_section = False
            continue
        if not in_section or not line.startswith("|"):
            continue
        cells = split_row(line)
        if len(cells) < 2:
            continue
        method = cells[0].strip()
        if method not in HTTP_METHODS:
            continue  # 表头 / 分隔行 / 通配行 "*"
        for match in BACKTICK_RE.finditer(cells[1]):
            path = re.split(r"[?#]", match.group(1))[0]
            if (method, path) in EXCLUDED_OPERATIONS or path in EXCLUDED_PATHS:
                continue
            if "{service}" in path:
                for svc in DEAD_LETTER_SERVICES:
                    ops.add((method, path.replace("{service}", svc)))
                continue
            ops.add((method, path))
    if not ops:
        raise SystemExit("§九 解析结果为空：解析器与文档形态不符")
    return ops


def parse_openapi(path: Path) -> tuple[set[tuple[str, str]], list[str]]:
    if not path.is_file():
        raise SystemExit(f"OpenAPI 生成物缺失: {path}（先运行 make swag）")
    doc = json.loads(path.read_text(encoding="utf-8"))
    if doc.get("openapi") != "3.1.0":
        raise SystemExit(f"OpenAPI 版本必须是 3.1.0，got {doc.get('openapi')!r}")
    paths = doc.get("paths") or {}
    if not paths:
        raise SystemExit("OpenAPI paths 为空")
    ops: set[tuple[str, str]] = set()
    duplicates: list[str] = []
    seen: set[tuple[str, str]] = set()
    for path, item in paths.items():
        if not isinstance(item, dict):
            continue
        for method in item:
            upper = method.upper()
            if upper not in HTTP_METHODS:
                continue  # parameters / summary 等非操作键
            # 与 §九 侧对称归一：排除不经 gateway 的操作与仅 HTML/静态路径，
            # 并把 {service} 路径参数展开为五服务白名单（两侧表示同一组具体端点）。
            if (upper, path) in EXCLUDED_OPERATIONS or path in EXCLUDED_PATHS:
                continue
            concrete = [path.replace("{service}", svc) for svc in DEAD_LETTER_SERVICES] if "{service}" in path else [path]
            for real in concrete:
                key = (upper, real)
                if key in seen:
                    duplicates.append(f"{upper} {real}")
                seen.add(key)
                ops.add(key)
    return ops, duplicates


def main(argv: list[str]) -> int:
    if len(argv) != 2:
        print(__doc__)
        return 2
    doc_ops, duplicates = parse_openapi(Path(argv[1]))
    spec_ops = parse_section9()

    missing = sorted(spec_ops - doc_ops)
    extra = sorted(doc_ops - spec_ops)

    failed = False
    if duplicates:
        failed = True
        print(f"OpenAPI 重复操作 {len(duplicates)} 项:")
        for item in sorted(duplicates):
            print(f"  duplicate {item}")
    if missing:
        failed = True
        print(f"§九 有而 OpenAPI 缺失 {len(missing)} 项:")
        for method, path in missing:
            print(f"  missing {method} {path}")
    if extra:
        failed = True
        print(f"OpenAPI 有而 §九 未登记 {len(extra)} 项:")
        for method, path in extra:
            print(f"  extra   {method} {path}")

    if failed:
        return 1
    print(f"openapi_diff: {len(spec_ops)} 个操作双向一致（§九 == OpenAPI 3.1）")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))