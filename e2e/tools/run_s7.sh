#!/usr/bin/env bash
# 阶段 7 journey 本地整轮运行 + go test 守卫 + 真实 canary 脱敏扫描。
# 用法：E2E_ENV_FILE=<本地环境脚本> bash e2e/tools/run_s7.sh [RunID]
# 不传 E2E_ENV_FILE 时，直接使用调用者已导出的 E2E_* 环境。
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT" || exit 2

if [ -n "${E2E_ENV_FILE:-}" ]; then
  if [ ! -f "$E2E_ENV_FILE" ]; then
    echo "E2E_ENV_FILE 不存在: $E2E_ENV_FILE" >&2
    exit 2
  fi
  set -a
  # shellcheck disable=SC1090
  . "$E2E_ENV_FILE"
  set +a
fi

RUN_ID="${1:-s7$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')}"
JSON="tmp/e2e/s7-${RUN_ID}.json"
EVID="tmp/e2e/${RUN_ID}"
REQUIRE="tmp/e2e/${RUN_ID}.require.txt"
CANARY="tmp/e2e/.canary-${RUN_ID}"

cleanup() {
  rm -f "$CANARY" "$REQUIRE"
}
trap cleanup EXIT

python3 - "$ROOT/e2e/journey" "$REQUIRE" <<'PY'
import os, re, sys
journey_dir, out_path = sys.argv[1], sys.argv[2]
names = set()
for name in os.listdir(journey_dir):
    if not name.endswith('.go'):
        continue
    for line in open(os.path.join(journey_dir, name), encoding='utf-8'):
        m = re.match(r'^func (Test[A-Za-z0-9_]+)\(', line)
        if m:
            names.add(m.group(1))
with open(out_path, 'w', encoding='utf-8') as f:
    f.write('journey=' + ','.join(sorted(names)) + '\n')
PY
prep_rc=$?
if [ "$prep_rc" -ne 0 ]; then exit "$prep_rc"; fi

echo "RunID=$RUN_ID"
(cd "$ROOT/e2e" && GOWORK=off go test -json -p=1 -count=1 -timeout=30m ./journey > "$ROOT/$JSON")
go_rc=$?

python3 "$ROOT/e2e/tools/check_go_test.py" --expect-package journey --min-pass journey=39 --require "$(cat "$REQUIRE")" < "$JSON"
check_rc=$?

python3 "$ROOT/e2e/tools/scan_evidence.py" --self-test
selftest_rc=$?

(
  umask 077
  {
    printf '%s\n' "${E2E_BOOTSTRAP_ADMIN_PASSWORD:-}" "${E2E_JWT_SECRET:-}"
    for k in USER PRODUCT ORDER SOURCING PAYMENT CA; do
      eval "dsn=\${E2E_OBSERVER_DSN_${k}:-}"
      if [ -n "$dsn" ]; then
        p="${dsn#*:}"; p="${p%%@*}"
        [ -n "$p" ] && printf '%s\n' "$p"
      fi
    done
  } > "$CANARY"
)
chmod 600 "$CANARY"
python3 "$ROOT/e2e/tools/scan_evidence.py" "$EVID" "$JSON" \
  --canary "$CANARY" --run-id "$RUN_ID" \
  --write-summary "tmp/e2e/s7-redaction-${RUN_ID}.json"
scan_rc=$?

if [ "$go_rc" -ne 0 ]; then exit "$go_rc"; fi
if [ "$check_rc" -ne 0 ]; then exit "$check_rc"; fi
if [ "$selftest_rc" -ne 0 ]; then exit "$selftest_rc"; fi
exit "$scan_rc"
