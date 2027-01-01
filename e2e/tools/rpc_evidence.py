#!/usr/bin/env python3
"""生成阶段 8 RPC 所需的同 commit 直接契约/集成证据（仅标准库）。

每组产出一份去掉 Output 字段的 `go test -json` 日志与一行索引（tmp/e2e/s8-direct/evidence.json）。
contract 的 TestContract_CoverageBinding 按当前 commit 核验索引，并核对各组命令与本文件的 RUNS 一致、
点名的承接用例确有 pass 事件——所以这里的组名/命令/点名用例须与该用例的 directGroupCmd / rpcEvidenceRows 同步。
"""
from __future__ import annotations

import json
import os
from pathlib import Path
import subprocess
import sys


# require：{包后缀: [必须 pass 的用例名]}——仅集成覆盖的 RPC 所依赖的承接用例，拼错或未执行即判失败。
RUNS = [
    {
        "group": "user",
        "cwd": "services/user-svc",
        "args": ["go", "test", "-json", "-race", "-count=1", "./internal/grpc"],
        "packages": ["grpc"],
        "log": "user-grpc.json",
        "cmd": "cd services/user-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
    },
    {
        "group": "product",
        "cwd": "services/product-svc",
        "args": ["go", "test", "-json", "-race", "-count=1", "./internal/grpc"],
        "packages": ["grpc"],
        "require": {"grpc": ["TestListProducts_PaginationClamped"]},
        "log": "product-grpc.json",
        "cmd": "cd services/product-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
    },
    # 阶段 9 第 6 类：支付随机性使外部 RedeemCoupon 可能先后发生，确定性并发由真实 product 集成承接。
    {
        "group": "product-integration",
        "cwd": "services/product-svc",
        "args": ["go", "test", "-json", "-tags=integration", "-count=1", "-timeout=8m",
                 "-run", "^TestIntegration_ConcurrentRedeem$", "./internal/integration"],
        "packages": ["integration"],
        "require": {"integration": ["TestIntegration_ConcurrentRedeem"]},
        "log": "product-redeem-concurrent.json",
        "cmd": "cd services/product-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m "
               "-run '^TestIntegration_ConcurrentRedeem$' ./internal/integration",
    },
    {
        "group": "order",
        "cwd": "services/order-svc",
        "args": ["go", "test", "-json", "-race", "-count=1", "./internal/grpc"],
        "packages": ["grpc"],
        "log": "order-grpc.json",
        "cmd": "cd services/order-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
    },
    {
        "group": "sourcing",
        "cwd": "services/sourcing-svc",
        "args": ["go", "test", "-json", "-race", "-count=1", "./internal/grpc"],
        "packages": ["grpc"],
        "log": "sourcing-grpc.json",
        "cmd": "cd services/sourcing-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
    },
    {
        "group": "ca",
        "cwd": "services/ca-svc",
        "args": ["go", "test", "-json", "-race", "-count=1", "./internal/certificate", "./internal/contract"],
        "packages": ["certificate", "contract"],
        "log": "ca-contract.json",
        "cmd": "cd services/ca-svc && GOPROXY=off go test -json -race -count=1 ./internal/certificate ./internal/contract",
    },
    {
        "group": "payment",
        "cwd": "services/payment-svc",
        "args": ["go", "test", "-json", "-tags=integration", "-count=1", "-timeout=8m", "./internal/integration"],
        "packages": ["integration"],
        "log": "payment-integration.json",
        "cmd": "cd services/payment-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m ./internal/integration",
    },
    # 仅集成覆盖的 RPC（覆盖台账 F）与 E10⑩（03 §8.4）：点名承接的集成测试函数，逐轮按当前 commit 重取。
    {
        "group": "ca-integration",
        "cwd": "services/ca-svc",
        "args": ["go", "test", "-json", "-tags=integration", "-count=1", "-timeout=8m",
                 "-run", "^TestIntegration_GetCertificate$", "./internal/certificate"],
        "packages": ["certificate"],
        "require": {"certificate": ["TestIntegration_GetCertificate"]},
        "log": "ca-integration.json",
        "cmd": "cd services/ca-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m "
               "-run '^TestIntegration_GetCertificate$' ./internal/certificate",
    },
    {
        "group": "order-integration",
        "cwd": "services/order-svc",
        "args": ["go", "test", "-json", "-tags=integration", "-count=1", "-timeout=12m",
                 "-run", "^(TestRedeemTransient_QueryAndRetry|TestCancel_PaymentRace|TestCancelRefund_DoublePathConcurrent)$", "./internal/integration"],
        "packages": ["integration"],
        "require": {"integration": ["TestRedeemTransient_QueryAndRetry", "TestCancel_PaymentRace", "TestCancelRefund_DoublePathConcurrent"]},
        "log": "order-integration.json",
        "cmd": "cd services/order-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=12m "
               "-run '^(TestRedeemTransient_QueryAndRetry|TestCancel_PaymentRace|TestCancelRefund_DoublePathConcurrent)$' ./internal/integration",
    },
    # 阶段 9 第 8 类（并发首条 WS 消息）：notify WS 帧处理无逐帧 tracing，Jaeger 区间重叠不适用，
    # 并发语义由本组同 commit 集成证据承接（20 goroutine 并发首条消息 → 会话恰 1 行 / seq 1..20 排列）。
    {
        "group": "notify",
        "cwd": "services/notify-svc",
        "args": ["go", "test", "-json", "-tags=integration", "-count=1", "-timeout=8m",
                 "-run", "^TestMust_ConversationConcurrentCreate$", "./internal/integration"],
        "packages": ["integration"],
        "require": {"integration": ["TestMust_ConversationConcurrentCreate"]},
        "log": "notify-ws-concurrent.json",
        "cmd": "cd services/notify-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m "
               "-run '^TestMust_ConversationConcurrentCreate$' ./internal/integration",
    },
    # GW2④：上游「响应头写出后断开 / 超时 / 连接失败」的截断响应与 502/504 确定性故障（03 §8.3）。
    # 真实下游停止仍归阶段 12 ./disruptive；本组只承接 gateway 集成测试的同 commit 证据。
    {
        "group": "gateway",
        "cwd": "services/gateway",
        "args": ["go", "test", "-json", "-short", "-race", "-count=1",
                 "-run", "^TestProxy_UpstreamFailures$", "./internal/integration"],
        "packages": ["integration"],
        "require": {"integration": ["TestProxy_UpstreamFailures"]},
        "log": "gateway-upstream.json",
        "cmd": "cd services/gateway && GOPROXY=off go test -json -short -race -count=1 "
               "-run '^TestProxy_UpstreamFailures$' ./internal/integration",
    },
]


def git(root: Path, *args: str) -> str:
    return subprocess.check_output(["git", *args], cwd=root, text=True)


def dirty_paths(root: Path) -> list[str]:
    """未提交改动的路径（工作区状态）。按 NUL 分隔解析：文本形态的行以状态列开头（如 " M path"），
    先 strip 再切 line[3:] 会吃掉首行的前导空格、把路径截成 "akefile" 这类残缺值；
    改名/复制条目在路径后再跟一个原路径字段，跳过。"""
    entries = git(root, "status", "--porcelain=v1", "-z").split("\0")
    paths: list[str] = []
    index = 0
    while index < len(entries):
        entry = entries[index]
        index += 1
        if not entry:
            continue
        if entry[0] in "RC":
            index += 1
        paths.append(entry[3:])
    return paths


def sanitized_events(raw: str) -> tuple[str, list[dict]]:
    lines: list[str] = []
    events: list[dict] = []
    for line in raw.splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            lines.append(line)
            continue
        if not isinstance(event, dict):
            lines.append(line)
            continue
        event.pop("Output", None)
        events.append(event)
        lines.append(json.dumps(event, ensure_ascii=False, separators=(",", ":")))
    return "\n".join(lines) + ("\n" if lines else ""), events


def main() -> int:
    root = Path(__file__).resolve().parents[2]
    out_dir = root / "tmp" / "e2e" / "s8-direct"
    out_dir.mkdir(parents=True, exist_ok=True)
    commit = git(root, "rev-parse", "HEAD").strip()
    paths = dirty_paths(root)
    index_path = out_dir / "evidence.json"
    index_path.write_text(json.dumps({
        "git_commit": commit,
        "workspace_clean": not paths,
        "runs": [],
        "error": "直接证据生成未完成",
    }, ensure_ascii=False, indent=2) + "\n")

    env = os.environ.copy()
    env["GOPROXY"] = "off"
    records = []
    for run in RUNS:
        proc = subprocess.run(
            run["args"], cwd=root / run["cwd"], env=env,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
        )
        sanitized, events = sanitized_events(proc.stdout)
        log_rel = f"tmp/e2e/s8-direct/{run['log']}"
        (root / log_rel).write_text(sanitized)

        checker_args = [sys.executable, str(root / "e2e" / "tools" / "check_go_test.py")]
        for package in run["packages"]:
            checker_args.extend(["--expect-package", package, "--min-pass", f"{package}=1"])
        for package, names in run.get("require", {}).items():
            checker_args.extend(["--require", f"{package}={','.join(names)}"])
        checked = subprocess.run(checker_args, cwd=root, input=sanitized, text=True,
                                 stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        print(checked.stdout, end="")
        passed = {
            f"{event.get('Package', '')}::{event.get('Test', '')}"
            for event in events
            if event.get("Action") == "pass" and event.get("Test") and "/" not in event["Test"]
        }
        failed = sum(event.get("Action") == "fail" for event in events)
        skipped = sum(event.get("Action") == "skip" for event in events)
        record = {
            "group": run["group"],
            "cmd": run["cmd"],
            "log": log_rel,
            "top_level_pass": len(passed),
            "failed": failed,
            "skipped": skipped,
            "exit_code": proc.returncode,
        }
        records.append(record)
        if proc.returncode != 0 or checked.returncode != 0:
            print(f"rpc_evidence: FAIL（{run['group']}，证据 {log_rel}）", file=sys.stderr)
            return 1

    # 直接证据脱敏：结论由本轮实际扫描得出（scan_evidence.py，退出 1 即失败），不写死「0 命中」。
    scan = subprocess.run(
        [sys.executable, str(root / "e2e" / "tools" / "scan_evidence.py"),
         *[str(root / r["log"]) for r in records]],
        cwd=root, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
    )
    print(scan.stdout, end="")
    scan_summary = next((ln for ln in scan.stdout.splitlines() if ln.startswith("scan_evidence:")), "")
    if scan.returncode != 0:
        print("rpc_evidence: FAIL（直接证据脱敏扫描未通过）", file=sys.stderr)
        return 1

    doc = {
        "run_id": f"s8-direct-{commit[:7]}",
        "git_commit": commit,
        "workspace_clean": not paths,
        "dirty_paths": paths,
        "services_unchanged": not any(path.startswith("services/") for path in paths),
        "evidence_redaction": f"go test -json 的 Output 字段已移除，仅保留测试事件与计时；{scan_summary}",
        "runs": records,
    }
    index_path.write_text(json.dumps(doc, ensure_ascii=False, indent=2) + "\n")
    print(f"rpc_evidence: OK（{len(records)} 组，{sum(r['top_level_pass'] for r in records)} 个顶层用例，{index_path}）")
    return 0


if __name__ == "__main__":
    sys.exit(main())
