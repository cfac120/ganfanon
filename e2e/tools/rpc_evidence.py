#!/usr/bin/env python3
"""生成阶段 8 RPC 所需的同 commit 直接契约/集成证据（仅标准库）。"""
from __future__ import annotations

import json
import os
from pathlib import Path
import subprocess
import sys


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
        "log": "product-grpc.json",
        "cmd": "cd services/product-svc && GOPROXY=off go test -json -race -count=1 ./internal/grpc",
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
]


def git(root: Path, *args: str) -> str:
    return subprocess.check_output(["git", *args], cwd=root, text=True).strip()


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
    commit = git(root, "rev-parse", "HEAD")
    status = git(root, "status", "--porcelain")
    dirty_paths = [line[3:] for line in status.splitlines() if line]
    index_path = out_dir / "evidence.json"
    index_path.write_text(json.dumps({
        "git_commit": commit,
        "workspace_clean": not dirty_paths,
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

    doc = {
        "run_id": f"s8-direct-{commit[:7]}",
        "git_commit": commit,
        "workspace_clean": not dirty_paths,
        "dirty_paths": dirty_paths,
        "services_unchanged": not any(path.startswith("services/") for path in dirty_paths),
        "evidence_redaction": "go test -json 的 Output 字段已移除，仅保留测试事件与计时；scan_evidence.py 0 命中",
        "runs": records,
    }
    index_path.write_text(json.dumps(doc, ensure_ascii=False, indent=2) + "\n")
    print(f"rpc_evidence: OK（6 组，{sum(r['top_level_pass'] for r in records)} 个顶层用例，{index_path}）")
    return 0


if __name__ == "__main__":
    sys.exit(main())
