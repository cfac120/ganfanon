#!/usr/bin/env python3
"""scan_evidence.py — E2E 证据目录脱敏扫描（仅 Python 标准库）。

权威源：总述 §4.3 纪律 5（GC46）、§7「证据脱敏：…在日志与证据中命中=0」。
用法：
  python3 e2e/tools/scan_evidence.py <证据目录或文件>... [--canary 文件] [--run-id ID] [--write-summary 输出.json]
  python3 e2e/tools/scan_evidence.py --self-test
退出 0 = 全部检查 0 命中；退出 1 = 任一检查命中（逐项打印 文件:行号:检查名:次数，不回显命中内容）；
退出 2 = 用法错误 / 路径不存在 / canary 文件不可读或权限过宽 / 自检失败。

检查项即「所查值的类别清单」，随 summary 落盘：
  jwt                     三段式 JWT（eyJ…）。
  token_key               access_token / refresh_token / id_token / pay_token / token / jwt / bearer
                          及 *_token / *_jwt / *_bearer 键的值未脱敏。
  secret_key              口令、OTP、私钥、签名、密钥、凭据、DSN 等禁入键的值未脱敏
                          （键集合与 testkit.IsSensitiveKey 同口径；must_change_password 不在其中）。
  private_key_or_cert_pem 私钥 / 证书 PEM 块（公钥 PEM 不算）。
  url_credential_param    URL query 里的 token / 签名 / 访问密钥参数未脱敏。
  url_userinfo            URL userinfo（scheme://user:pass@）的口令未脱敏。
  mysql_dsn_password      Go MySQL DSN 的口令段未脱敏。
  sensitive_header        authorization / cookie / set-cookie 头的值未脱敏。
  struct_field_leak       Go 结构体 %+v / %#v 形态的敏感字段（键名以 Token / Password / Secret / OTP /
                          Signature / PrivateKey / Credential 结尾）值未脱敏——断言失败处 t.Fatalf("%+v", v)
                          会把带 pay_token / access_token 的结构体原样打进测试输出，JSON 键值规则识别不了。
  map_value_leak          Go map %v 形态的敏感键（snake_case：pay_token / access_token / password 等）
                          无引号 key:value 值未脱敏（如 map[... pay_token:64hex ...]）——与 token_key 同为
                          引号规则的盲区。
  otp_code_beside_email   与 email 同行的 6 位数字 code（OTP 在请求体里的键名是 code）。
  unmasked_email          本地部分未掩码的邮箱（掩码形态为 x***@）。
  canary                  --canary 文件列出的精确值（可选；值不回显）。

证据文件是 JSON Lines：响应体以转义后的 JSON 字符串出现（内层引号形如 \\"），各检查对可选的反斜杠做了兼容；
截断在 token 中间的响应体同样会命中。命中只报位置与检查名——把命中内容打印出来本身就违反纪律 5。
"""
from __future__ import annotations

import argparse
import json
import os
import re
import stat
import sys

# _Q 匹配一个引号，兼容 JSON 字符串内转义后的 \"；_NOT_REDACTED 排除已脱敏的 [REDACTED]。
_Q = r'\\?"'
_NOT_REDACTED = r'(?!\\?\[REDACTED)'
# 值到下一个引号或反斜杠为止，且非空（空串不是泄露）。
_VALUE = r'([^"\\]+)'

_SUFFIX_SECRET = (
    r"_password|_passwd|_pwd|_secret|_otp|_otp_code|_verification_code|_api_key|_apikey|"
    r"_access_key|_secret_key|_private_key|_privkey|_pem|_credential|_credentials|"
    r"_signature|_dsn|_database_url"
)


def _kv(keys: str) -> re.Pattern[str]:
    """JSON 键值形态：键被引号包裹、值非空且不是 [REDACTED] 即命中。"""
    return re.compile(_Q + r"(" + keys + r")" + _Q + r"\s*:\s*" + _Q + _NOT_REDACTED + _VALUE, re.IGNORECASE)


# 检查名 → 正则。token_key 在 secret_key 之前评估，两者命中的键互不重叠。
PATTERNS: dict[str, re.Pattern[str]] = {
    "jwt": re.compile(r"\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b"),
    "token_key": _kv(r"access_token|refresh_token|id_token|pay_token|token|jwt|bearer"
                     r"|[a-z0-9]+(?:_token|_jwt|_bearer)"),
    "secret_key": _kv(
        r"password|passwd|pwd|otp|otp_code|verification_code|verify_code|secret|credential|credentials|"
        r"client_secret|api_secret|private_key|privkey|key_pem|cert_pem|signature|pop_signature|api_key|apikey|"
        r"access_key|secret_key|aws_access_key_id|aws_secret_access_key|s3_access_key|s3_secret_key|"
        r"smtp_password|smtp_pass|smtp_auth|new_password|old_password|dsn|database_url"
        r"|[a-z0-9]+(?:" + _SUFFIX_SECRET + r")"
    ),
    "private_key_or_cert_pem": re.compile(r"-----BEGIN (?:RSA |EC |ENCRYPTED )?(?:PRIVATE KEY|CERTIFICATE)-----"),
    # 证据行是 json.Marshal 后的文本：`?` 与 `=` 不转义，`&` 转义为字面量 \u0026（反斜杠 + u0026），
    # 分隔符须同时认两种形态，否则第二个及之后的凭据参数整类漏检。值到反斜杠/引号/空白为止。
    "url_credential_param": re.compile(
        r"(?i)(?:[?&]|\\u0026)(?:token|access_token|refresh_token|pay_token|jwt|signature|x-amz-signature|x-amz-credential|"
        r"x-amz-security-token|awsaccesskeyid)=" + _NOT_REDACTED + r"([^&\s<>\"'\\]+)"
    ),
    "url_userinfo": re.compile(r"(?i)\b[a-z][a-z0-9+.-]*://[^/\s:@\"\\]+:" + _NOT_REDACTED + r"([^@\s/\"\\]+)@"),
    "mysql_dsn_password": re.compile(r"\b[A-Za-z0-9_.-]+:" + _NOT_REDACTED + r"([^@\s\"\\]+)@tcp\("),
    "sensitive_header": _kv(r"authorization|cookie|set-cookie"),
    # 驼峰键 + 冒号/等号（Go %+v / %#v）：键名以敏感词结尾；值非空、不是 [REDACTED]，且不是紧随其后的
    # 另一个字段名（空值字段后面跟字段时不误报）。snake_case 键（access_token 等）由 token_key 负责。
    "struct_field_leak": re.compile(
        r"(?<![A-Za-z0-9_])[A-Za-z]*(?:Token|Password|Passwd|Pwd|Secret|Otp|OTP|Signature|PrivateKey|Credential)"
        r"""["']?\s*[:=]\s*["']?(?!\[REDACTED])(?![A-Za-z0-9_]+["']?\s*[:=])[A-Za-z0-9+/=_.\-]{8,}"""
    ),
    # Go map %v 形态：无引号 snake_case 键 + 冒号 + 非空值（如 map[amount:31.50 pay_token:64hex]）。
    # 键名限定为敏感凭据词（不匹配普通字段）；引号包裹的 JSON 形态由 token_key/secret_key 负责。
    "map_value_leak": re.compile(
        r"(?<![A-Za-z0-9_\"])(?:access_token|refresh_token|id_token|pay_token|"
        r"new_password|old_password|password|passwd|otp_code|verification_code|"
        r"pop_signature|private_key|secret_key|api_key|client_secret|smtp_password|"
        r"authorization|set-cookie|cookie)"
        r"\s*:\s*(?!\[REDACTED])([A-Za-z0-9+/=_.\-]{8,})"
    ),
}
CHECKS = list(PATTERNS) + ["otp_code_beside_email", "unmasked_email", "canary"]

_OTP_CODE = re.compile(_Q + r"code" + _Q + r"\s*:\s*" + _Q + r"\d{6}(?!\d)")
_EMAIL_KEY = re.compile(_Q + r"email" + _Q, re.IGNORECASE)
# 本地部分不含 * ：掩码形态 x***@ 自然不匹配。
_UNMASKED_EMAIL = re.compile(r"(?<![A-Za-z0-9._%+-])[A-Za-z0-9._%+-]+@(?:[A-Za-z0-9-]+\.)+[A-Za-z]{2,}")

MIN_CANARY_LEN = 6
MAX_REPORT_LINES = 200

# 自检样本：脏样本须命中指定检查，干净样本须 0 命中。
SELFTEST_DIRTY = [
    ("jwt", r'{"body":"{\"access_token\":\"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1MSJ9.c2lnbmF0dXJlIn0\"}"}'),
    ("token_key", r'{"body":"{\"refresh_token\":\"rtn-0123456789\"}"}'),
    ("token_key", r'{"body":"{\"access_token\":\"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1MSJ'),
    ("secret_key", r'{"body":"{\"new_password\":\"Xk9aBc2dEf3gH4i5\"}"}'),
    ("secret_key", r'{"body":"{\"pop_signature\":\"MEUCIQDxyz\"}"}'),
    ("private_key_or_cert_pem", "-----BEGIN RSA PRIVATE KEY-----\nMIIB\n-----END RSA PRIVATE KEY-----"),
    ("private_key_or_cert_pem", "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"),
    ("url_credential_param", "WS 拨号 ws://127.0.0.1:8089/ws/chat?token=abc.def.ghi 失败"),
    ("url_credential_param", "https://localhost:9000/b/k?X-Amz-Signature=deadbeef"),
    # 以下为证据行实际形态（Go json.Marshal 转义后）：凭据参数排在 \u0026 之后。
    ("url_credential_param", r'{"msg":"WS 拨号 ws://127.0.0.1:8089/ws/chat?chat_id=c-1f3a\u0026token=abc.def.ghi: bad handshake"}'),
    ("url_credential_param", r'{"body":"{\"upload_url\":\"https://localhost:9000/b/k?X-Amz-Algorithm=AWS4-HMAC-SHA256\u0026X-Amz-Signature=deadbeef\"}"}'),
    ("url_credential_param", r'{"msg":"redirect to /cb?state=s1\u0026token=abc\u0026next=/x"}'),
    ("url_userinfo", "https://user:hunter2@example.invalid/x"),
    ("mysql_dsn_password", "e2e_ro_user:secretpw@tcp(127.0.0.1:3306)/user_db"),
    ("sensitive_header", r'{"headers":{"Set-Cookie":"sid=abc123"}}'),
    ("otp_code_beside_email", r'{"email":"a-run1-1@e2e.invalid","code":"012345"}'),
    ("unmasked_email", r'{"email":"custa-run1-1@e2e.invalid"}'),
    ("struct_field_leak", "order_pay_test.go:34: 收银台字段不符: {PaymentNo:PAY1 Amount:100.00 PayToken:0123456789abcdef0123 OrderID:6f1c}"),
    ("struct_field_leak", 'login_test.go:9: token 不符: main.loginTokens{AccessToken:"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1MSJ9.c2lnbmF0dXJlIn0", RefreshToken:"rtn-0123456789"}'),
    ("struct_field_leak", "staff.go: Password:Xk9aBc2dEf3gH4i5 Role:sales"),
    # Go map %v 形态（无引号 key:value）。
    ("map_value_leak", "order_pay_test.go:34: 收银台字段不符: map[amount:31.50 pay_token:0123456789abcdef0123 payment_no:PAY1]"),
    ("map_value_leak", "login_test.go:9: map[access_token:eyJhbGciOiJIUzI1NiJ9 refresh_token:rtn-0123456789]"),
    ("map_value_leak", "credit_test.go:3: map[password:Xk9aBc2dEf3gH4i5]"),
]
SELFTEST_CLEAN = [
    r'{"method":"POST","path":"/api/v1/auth/login","status":200,"body":"{\"access_token\":\"[REDACTED]\",\"expires_in\":900,\"must_change_password\":true,\"refresh_token\":\"[REDACTED]\"}"}',
    r'{"body":"{\"cert_id\":\"CERT-7f2d8492\",\"country\":\"BQ\",\"created_at\":\"2026-12-17T14:28:49.335Z\",\"email\":\"c***@e2e.invalid\",\"must_change_password\":false}"}',
    r'{"body":"{\"code\":40300,\"message\":\"supplier account is under review\",\"trace_id\":\"4f0c\"}"}',
    r'{"body":"{\"email\":\"e***@example.invalid\",\"code\":40001,\"message\":\"x\",\"trace_id\":\"t\"}"}',
    r'{"value":{"email":"e***@example.invalid","self_healed":true}}',
    "WS 拨号 ws://127.0.0.1:8089/ws/chat?token=[REDACTED]: bad handshake",
    r'{"msg":"WS 拨号 ws://127.0.0.1:8089/ws/chat?chat_id=c-1f3a\u0026token=[REDACTED]: bad handshake"}',
    r'{"body":"{\"upload_url\":\"https://localhost:9000/b/k?X-Amz-Credential=[REDACTED]\u0026X-Amz-Signature=[REDACTED]\u0026X-Amz-Expires=300\"}"}',
    r'{"headers":{"Content-Type":"application/json","Set-Cookie":"[REDACTED]"}}',
    "e2e_ro_user:[REDACTED]@tcp(127.0.0.1:3306)/user_db",
    r'{"body":"{\"user_id\":\"u1\",\"name\":\"E2E custa fixA6539f1\",\"employee_no\":\"E2E-fixA6539f1-7\"}"}',
    "-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----",
    "order_pay_test.go:34: 收银台字段不符: {PaymentNo:PAY1 Amount:100.00 PayToken:[REDACTED] OrderID:6f1c MustChangePassword:true TokenCount:2}",
    'staff.go:12: {Email:c***@e2e.invalid MustChangePassword:false OldPassword: NewPassword: Status:active}',
    'order_create.go:40: {"must_change_password":false,"sales_bind_fallback":false,"message":"authorization token required"}',
    "map[payment_no:PAY1 status:INIT pay_token:[REDACTED]]",
    "map[amount:31.50 currency_code:USD status:SUCCESS]",
    "map[password_policy:length_10 message:authorization token required]",
]


def scan_line(line: str, canaries: list[str]) -> dict[str, int]:
    """返回一行里各检查的命中次数（只计数，不保留命中内容）。"""
    hits: dict[str, int] = {}
    for name, pattern in PATTERNS.items():
        n = len(pattern.findall(line))
        if n:
            hits[name] = n
    if _EMAIL_KEY.search(line) and _OTP_CODE.search(line):
        hits["otp_code_beside_email"] = len(_OTP_CODE.findall(line))
    n = len(_UNMASKED_EMAIL.findall(line))
    if n:
        hits["unmasked_email"] = n
    n = sum(line.count(value) for value in canaries)
    if n:
        hits["canary"] = n
    return hits


def iter_files(targets: list[str]) -> list[str]:
    files: list[str] = []
    for target in targets:
        if os.path.isdir(target):
            for root, _dirs, names in os.walk(target):
                files.extend(os.path.join(root, name) for name in sorted(names))
        elif os.path.isfile(target):
            files.append(target)
        else:
            raise FileNotFoundError(target)
    return files


def load_canaries(path: str | None) -> list[str]:
    if path is None:
        return []
    mode = stat.S_IMODE(os.stat(path).st_mode)
    if mode & 0o077:
        raise PermissionError(f"canary 文件权限 {mode:04o} 过宽，须 0600（内含口令/OTP/token 明文）")
    with open(path, encoding="utf-8") as f:
        values = [ln.strip() for ln in f]
    return [v for v in values if v and not v.startswith("#") and len(v) >= MIN_CANARY_LEN]


def write_summary(path: str, summary: dict) -> None:
    data = json.dumps(summary, ensure_ascii=False, indent=2) + "\n"
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        f.write(data)
    os.chmod(path, 0o600)


def self_test() -> int:
    failures = 0
    for check, text in SELFTEST_DIRTY:
        hits = scan_line(text, [])
        if check not in hits:
            failures += 1
            print(f"自检失败：脏样本未命中 {check}（命中 {hits or '无'}）")
    for text in SELFTEST_CLEAN:
        hits = scan_line(text, [])
        if hits:
            failures += 1
            print(f"自检失败：干净样本误报 {hits}")
    if failures:
        print(f"scan_evidence self-test: FAIL（{failures} 项不符）")
        return 2
    print(f"scan_evidence self-test: OK（{len(SELFTEST_DIRTY)} 个脏样本全部命中，{len(SELFTEST_CLEAN)} 个干净样本 0 命中）")
    return 0


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(
        prog="scan_evidence",
        description="E2E 证据脱敏扫描：命中即失败，只报位置与检查名，不回显命中内容。",
    )
    ap.add_argument("targets", nargs="*", metavar="路径", help="证据目录（递归）或文件，可多个")
    ap.add_argument("--canary", metavar="文件", help="逐行列出须 0 命中的精确值；权限须 0600；值不回显")
    ap.add_argument("--run-id", default="", help="写入 summary 的 RunID")
    ap.add_argument("--write-summary", metavar="输出.json", help="把扫描摘要（含检查项清单）写到该文件，权限 0600")
    ap.add_argument("--self-test", action="store_true", help="用内置脏/干净样本自检扫描器本身")
    args = ap.parse_args(argv)

    if args.self_test:
        return self_test()
    if not args.targets:
        ap.print_help()
        return 2

    try:
        files = iter_files(args.targets)
        canaries = load_canaries(args.canary)
    except (FileNotFoundError, NotADirectoryError) as e:
        print(f"scan_evidence: 路径不存在或不是文件：{e}", file=sys.stderr)
        return 2
    except PermissionError as e:
        print(f"scan_evidence: {e}", file=sys.stderr)
        return 2
    except OSError as e:
        print(f"scan_evidence: 读取失败：{e}", file=sys.stderr)
        return 2

    locations: list[str] = []
    files_scanned = 0
    lines_scanned = 0
    total_hits = 0
    for path in files:
        try:
            with open(path, "rb") as f:
                text = f.read().decode("utf-8", errors="replace")
        except OSError as e:
            print(f"scan_evidence: 读取失败：{e}", file=sys.stderr)
            return 2
        files_scanned += 1
        for lineno, line in enumerate(text.splitlines(), 1):
            lines_scanned += 1
            hits = scan_line(line, canaries)
            if not hits:
                continue
            total_hits += sum(hits.values())
            for name, n in sorted(hits.items()):
                locations.append(f"{path}:{lineno}: {name} ×{n}")

    summary = {
        "tool": "scan_evidence.py",
        "run_id": args.run_id,
        "targets": args.targets,
        "files_scanned": files_scanned,
        "lines_scanned": lines_scanned,
        "total_hits": total_hits,
        "checks": CHECKS,
        "canary_values": len(canaries),
    }
    if args.write_summary:
        try:
            write_summary(args.write_summary, summary)
        except OSError as e:
            print(f"scan_evidence: 写 summary 失败：{e}", file=sys.stderr)
            return 2

    print(f"scan_evidence: {'FAIL' if total_hits else 'OK'}（{files_scanned} 个文件，{lines_scanned} 行，"
          f"{total_hits} 命中；canary 值 {len(canaries)} 个）")
    print(f"检查项：{', '.join(CHECKS)}")
    if locations:
        for loc in locations[:MAX_REPORT_LINES]:
            print(f"  - {loc}")
        if len(locations) > MAX_REPORT_LINES:
            print(f"  … 其余 {len(locations) - MAX_REPORT_LINES} 处略")
        print("scan_evidence: FAIL（命中内容不回显，按 位置:检查名 到对应文件核对）")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
