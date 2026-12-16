#!/usr/bin/env python3
"""check_go_test.py — `go test -json` 结果守卫（仅 Python 标准库）。

权威源：总述 §5.2、阶段 4 第 1 条（必需用例不得 t.Skip）、纪律 8（不得用 t.Skip / 放宽断言消红）。
用法：go test -json ... | python3 e2e/tools/check_go_test.py \\
        --expect-package smoke --min-pass smoke=3 --require smoke=TestA,TestB
退出 0 = 全部检查成立；退出 1 = 任一检查未过（回放 go test 输出）；退出 2 = 用法错误 / 输入不是事件流。

防「静默绿」——以下情形 go test 自身退出 0，由本脚本判失败：
  * 包无测试文件（[no test files]）或 -run 过滤后没有任何用例被执行；
  * 任一用例被跳过（t.Skip / t.Skipf / testing.Short 短路），列出用例名；
  * 指定的包 / 用例名拼错后零匹配。
另：任何 fail（含 build-fail）同样判失败——须配 pipefail（GitHub Actions 用 shell: bash），
否则 go test 非零退出码会被管道吞掉，只剩本脚本的判定。

包名写导入路径后缀：`smoke` 匹配 github.com/<org>/<repo>/e2e/smoke。
--min-pass 的 N 只数顶层用例（子用例 TestX/sub 不计），是下限：新增用例不必改，低于下限才须有意识地改。
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys


_ENV_SECRET_MARKERS = (
    "PASSWORD", "PASSWD", "SECRET", "TOKEN", "DSN", "PRIVATE_KEY",
    "COOKIE", "AUTHORIZATION", "CREDENTIAL", "ACCESS_KEY", "HMAC_KEY",
    "MASTER_KEY", "EMAIL",
)
_URL_SECRET_RE = re.compile(
    r'(?i)([?&](?:token|access_token|refresh_token|pay_token|jwt|signature|'
    r'x-amz-signature|x-amz-credential|x-amz-security-token|awsaccesskeyid)=)[^&\s<>"\']+'
)
_HEADER_SECRET_RE = re.compile(
    r'(?im)([\"\']?(?:authorization|cookie|set-cookie)[\"\']?\s*[:=]\s*[\"\']?)[^\"\'\r\n,}]+'
)
_USERINFO_RE = re.compile(r'(?i)([a-z][a-z0-9+.-]*://[^/\s:@]+:)[^@\s/]+(@)')
_DSN_RE = re.compile(r'([A-Za-z0-9_.-]+:).+(@tcp\()')
_PEM_RE = re.compile(
    r'-----BEGIN (?:RSA )?(?:PRIVATE KEY|CERTIFICATE)-----.*?-----END (?:RSA )?(?:PRIVATE KEY|CERTIFICATE)-----',
    re.DOTALL,
)


def redact_output(text: str) -> str:
    for name, value in os.environ.items():
        if value and any(marker in name.upper() for marker in _ENV_SECRET_MARKERS):
            text = text.replace(value, '[REDACTED]')
    text = _URL_SECRET_RE.sub(r'\1[REDACTED]', text)
    text = _HEADER_SECRET_RE.sub(r'\1[REDACTED]', text)
    text = _USERINFO_RE.sub(r'\1[REDACTED]\2', text)
    text = _DSN_RE.sub(r'\1[REDACTED]\2', text)
    return _PEM_RE.sub('[REDACTED]', text)


class Package:
    def __init__(self) -> None:
        self.ran: set[str] = set()
        self.passed: set[str] = set()
        self.failed: set[str] = set()
        self.skipped: set[str] = set()
        self.output: list[str] = []
        self.build_failed = False
        self.result: str | None = None  # 包级 pass / fail / skip


def parse_min_pass(arg: str) -> tuple[str, int]:
    pkg, sep, value = arg.partition("=")
    if not sep or not pkg or not value.isdigit():
        raise argparse.ArgumentTypeError(f"{arg!r} 须为 <包后缀>=<正整数>")
    return pkg, int(value)


def parse_require(arg: str) -> tuple[str, list[str]]:
    pkg, sep, value = arg.partition("=")
    names = [n for n in value.split(",") if n]
    if not sep or not pkg or not names:
        raise argparse.ArgumentTypeError(f"{arg!r} 须为 <包后缀>=<用例名>[,<用例名>...]")
    return pkg, names


def matches(pkg: str, suffix: str) -> bool:
    return pkg == suffix or pkg.endswith("/" + suffix)


def top_level(names: set[str]) -> set[str]:
    return {n for n in names if "/" not in n}


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(
        prog="check_go_test",
        description="go test -json 结果守卫：零用例 / 跳过 / 失败 / 指定包与用例缺失均判失败。",
    )
    ap.add_argument("--expect-package", action="append", default=[], metavar="PKG",
                    help="导入路径以此后缀结尾的包必须出现在事件流中（可重复）")
    ap.add_argument("--min-pass", action="append", default=[], type=parse_min_pass, metavar="PKG=N",
                    help="该包通过的顶层用例数须 >= N（可重复）")
    ap.add_argument("--require", action="append", default=[], type=parse_require, metavar="PKG=T1,T2",
                    help="该包这些用例必须 pass（可重复）")
    args = ap.parse_args(argv)

    packages: dict[str, Package] = {}
    for lineno, line in enumerate(sys.stdin, 1):
        line = line.strip()
        if not line:
            continue
        try:
            ev = json.loads(line)
        except json.JSONDecodeError:
            ev = None
        if not isinstance(ev, dict):
            print(f"check_go_test: 第 {lineno} 行不是 go test -json 事件（输入须为 `go test -json` 的 stdout）")
            return 2
        action = ev.get("Action")
        # 构建事件（build-output / build-fail）只有 ImportPath，且形如 "<pkg> [<pkg>.test]"，去掉方括号后缀归入所属包
        pkg = ev.get("Package") or (ev.get("ImportPath") or "").split(" [", 1)[0]
        st = packages.setdefault(pkg, Package())
        if action == "build-fail":
            st.build_failed = True
        if "Output" in ev:
            st.output.append(str(ev["Output"]))
        test = ev.get("Test")
        if test:
            if action == "run":
                st.ran.add(test)
            elif action == "pass":
                st.passed.add(test)
            elif action == "fail":
                st.failed.add(test)
            elif action == "skip":
                st.skipped.add(test)
        elif action in ("pass", "fail", "skip"):
            st.result = action

    problems: list[str] = []
    if not packages:
        problems.append("未读到任何 go test 事件（go test 未产出 / 管道接错 / 包路径拼错）")

    for pkg, st in sorted(packages.items()):
        label = pkg or "<未知包>"
        if st.build_failed:
            problems.append(f"{label}: 构建失败（build-fail）")
        elif st.result == "fail":
            problems.append(f"{label}: 包失败")
        elif st.result == "skip" or not st.ran:
            problems.append(f"{label}: 未执行任何用例（[no test files] 或 -run 过滤后为空）")
        if st.failed:
            problems.append(f"{label}: 失败用例 {len(st.failed)} 个: " + ", ".join(sorted(st.failed)))
        if st.skipped:
            problems.append(
                f"{label}: 跳过用例 {len(st.skipped)} 个（必需用例不得 t.Skip）: " + ", ".join(sorted(st.skipped)))

    for suffix in args.expect_package:
        if not any(matches(p, suffix) for p in packages):
            problems.append(f"--expect-package {suffix}: 事件流中没有匹配的包（包路径拼错？）")

    for suffix, want in args.min_pass:
        hit = [p for p in packages if matches(p, suffix)]
        if not hit:
            problems.append(f"--min-pass {suffix}={want}: 事件流中没有匹配的包（包路径拼错？）")
            continue
        got = sum(len(top_level(packages[p].passed)) for p in hit)
        if got < want:
            problems.append(f"--min-pass {suffix}={want}: 实得顶层通过 {got}")

    for suffix, names in args.require:
        hit = [p for p in packages if matches(p, suffix)]
        if not hit:
            problems.append(f"--require {suffix}: 事件流中没有匹配的包（包路径拼错？）")
            continue
        passed: set[str] = set()
        for p in hit:
            passed |= packages[p].passed
        missing = [n for n in names if n not in passed]
        if missing:
            problems.append(f"--require {suffix}: 未通过的用例: " + ", ".join(missing))

    for pkg, st in sorted(packages.items()):
        print(f"{pkg or '<未知包>'}: 顶层通过 {len(top_level(st.passed))}，失败 {len(st.failed)}，"
              f"跳过 {len(st.skipped)}")
    if problems:
        print("check_go_test: FAIL")
        for p in problems:
            print(f"  - {p}")
        # -json 形态下日志里只有 JSON，不回放则看不到失败原因
        print("--- go test 输出回放 ---")
        for pkg, st in sorted(packages.items()):
            print(f"===== {pkg or '<未知包>'} =====")
            sys.stdout.write(redact_output("".join(st.output)))
        return 1
    print("check_go_test: OK")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
