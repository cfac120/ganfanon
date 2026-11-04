#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""需求文档机械层检查（CeramicTrade / ganfanon）

定位：只做"可 100% 覆盖、可重复复算"的结构性检查，不做语义判断。
输入：两份需求文档（默认 docs/superpowers/requirements.md 与 requirements-frontend.md）。
输出：Markdown 报告（--out）与返回值（1 = 发现需处理项，0 = 干净）。

检查项：
  A 定义表         —— 编号定义位置索引（首列为编号的表格行）
  B 撞号           —— 同号在两份文档中都有定义行 / 同文档内重复定义
  C 悬空引用       —— 引用的编号不在（定义 ∪ 封存）集合内
  D 表格列数一致性 —— 单个表格块内列数不齐
  E 缺号台账       —— 各系列 1..max 的缺号清单
  F 未登记前缀     —— 形似编号但前缀不在系列白名单内（噪声/新系列候选）
"""

import argparse
import os
import re
import sys
from collections import Counter, defaultdict

# ---------- 系列白名单（依据两份文档实际文法人工确认，2026-09-13） ----------
SERIES = [
    # 多字母系列
    "GC", "AD", "CL", "SP", "FW", "FE", "GW", "PR", "OR", "PAY", "SE", "CT",
    "CA", "EV", "DP", "FF", "OT", "CI", "LO", "OB", "CR", "ST", "INF",
    # 单字母系列（噪声风险高，报告中单独标注）
    "N", "U", "S", "J", "L", "M", "P", "E", "H", "G", "D", "C", "B", "K", "O", "W",
]
MULTI = [s for s in SERIES if len(s) > 1]
SINGLE = [s for s in SERIES if len(s) == 1]

# 形似编号但已知非需求编号（算法名 / 标准号 / 缩写），避免污染 F 段
NOISE_PREFIX = {
    "SHA", "HS", "PKCS", "AES", "UTF", "MD", "RFC", "TLS", "ISO", "IPV", "V2", "V1",
    "HTML", "HTTP", "HTTPS", "JWT", "RSA", "ECDSA", "ES", "GF", "AWS", "K8", "S3", "S5",
}

# 已知非需求编号的完整 token（形似编号，实为其他词）
NOISE_ID = {"K8s"}

# 已确知封存原因（来源：2026-09-12 修订记录）
SEALED_REASON = {
    "CL4": "删除并封存（2026-09-12 修订：CL4 重复条目）",
    "CL6": "删除并封存（2026-09-12 修订：空壳转发）",
    "CL35": "删除并封存（2026-09-12 修订：空壳转发）",
    "AD24": "删除并封存（2026-09-12 修订：与 AD17 重复）",
}

ID_DEF = re.compile(r"^([A-Z]{1,4})(\d{1,3})([a-z]?)(?=\s|$|\W)", re.UNICODE)


def parse_series(spec):
    """把 --series 参数（如 'GC,AD'）解析为白名单；未给出则用默认。"""
    if not spec:
        return MULTI, SINGLE
    want = [s.strip().upper() for s in spec.split(",") if s.strip()]
    return [s for s in want if len(s) > 1], [s for s in want if len(s) == 1]


def iter_id_tokens(text, multi, single):
    """产出 (前缀, 数字, 后缀字母, 起始偏移)。单字母系列要求更严格的边界。"""
    if multi:
        pat_m = re.compile(r"(?<![A-Za-z0-9_])(%s)(\d{1,3})([a-z]?)(?![0-9A-Za-z_])" % "|".join(multi))
        for m in pat_m.finditer(text):
            tok = f"{m.group(1)}{m.group(2)}{m.group(3)}"
            if tok in NOISE_ID:
                continue
            yield m.group(1), int(m.group(2)), m.group(3), m.start()
    if single:
        # 单字母：前后必须是行首/空白/标点/中文，且后随数字不接字母数字
        pat_s = re.compile(r"(?<![A-Za-z0-9_.])(%s)(\d{1,3})([a-z]?)(?![\dA-Za-z_])" % "|".join(single))
        for m in pat_s.finditer(text):
            tok = f"{m.group(1)}{m.group(2)}{m.group(3)}"
            if tok in NOISE_ID:
                continue
            yield m.group(1), int(m.group(2)), m.group(3), m.start()


def scan_file(path, multi, single):
    """扫描单份文档：定义行、引用、表格块、章节标题。"""
    raw = open(path, encoding="utf-8").read()
    lines = raw.split("\n")
    defs = {}                 # iid -> {"file","line","section","cell"}
    refs = []                 # (iid, file, line, section, snippet)
    tables = []               # (start_line, end_line, Counter(cols))
    section_top, section_sub = "", ""
    for idx, ln in enumerate(lines, 1):
        if ln.startswith("## "):
            section_top, section_sub = ln[3:].strip(), ""
        elif ln.startswith("### "):
            section_sub = ln[4:].strip()
        # 定义行：首列为编号的表格行
        if ln.startswith("|"):
            cells = ln.split("|")
            if len(cells) >= 3:
                first = cells[1].strip().strip("`* ")
                m = ID_DEF.match(first)
                # 只认「单元格就是编号本身」（允许尾部 🆕/* 标记）；"N5 角色限定回归"这类标签行不算定义
                if m and first[m.end():].strip(" \t*🆕") != "":
                    m = None
                if m:
                    iid = f"{m.group(1)}{m.group(2)}{m.group(3)}"
                    if iid not in defs:
                        defs[iid] = {
                            "file": path, "line": idx,
                            "section": f"{section_top} / {section_sub}" if section_sub else section_top,
                            "cell": first[:40],
                        }
                    else:
                        defs[iid]["dup"] = defs[iid].get("dup", []) + [idx]
                # 引用：同行其余单元格内的编号
                for name, num, suf, _ in iter_id_tokens(ln, multi, single):
                    refs.append((f"{name}{num}{suf}", path, idx,
                                 f"{section_top} / {section_sub}" if section_sub else section_top,
                                 ln.strip()[:90]))
        else:
            for name, num, suf, pos in iter_id_tokens(ln, multi, single):
                refs.append((f"{name}{num}{suf}", path, idx,
                             f"{section_top} / {section_sub}" if section_sub else section_top,
                             ln.strip()[:90]))
    # 表格块列数（先把单元格内的转义竖线 \| 换掉，避免误判列数）
    start, counts = None, Counter()
    for idx, ln in enumerate(lines, 1):
        if ln.startswith("|"):
            if start is None:
                start = idx
            counts[len(ln.replace("\\|", "\x00").split("|")) - 2] += 1
        else:
            if start is not None:
                if len(counts) > 1:
                    tables.append((start, idx - 1, counts))
                start, counts = None, Counter()
    if start is not None and len(counts) > 1:
        tables.append((start, len(lines), counts))
    return defs, refs, tables


def scan_pipe_defects(path):
    """D2 单元格内裸竖线（行内代码段里的未转义 |，会导致该行多出一列）；D3 行尾缺闭合竖线。"""
    raw_pipe, no_tail = [], []
    for i, ln in enumerate(open(path, encoding="utf-8"), 1):
        if not ln.startswith("|"):
            continue
        body = ln.rstrip("\n")
        if not body.rstrip().endswith("|"):
            no_tail.append(i)
        for m in re.finditer(r"`[^`]*`", body):
            span = m.group(0)
            if re.search(r"(?<!\\)\|", span):
                raw_pipe.append((i, span[:60]))
    return raw_pipe, no_tail


def scan_bold_parity(path):
    """D4 表格行内加粗标记未闭合（剔除行内代码段后 `**` 计数为奇数）。

    GFM 不嵌套同名标记：单元格内多一个 `**` 会使后半段的加粗范围整体位移，
    需求文档用加粗标「规范句 / 权威口径」，错位即让读者判不准哪句是硬口径。
    只报告、不影响退出码（与 D / D3 同档）。
    """
    bad = []
    for i, ln in enumerate(open(path, encoding="utf-8"), 1):
        if not ln.startswith("|"):
            continue
        body = re.sub(r"`[^`]*`", "", ln)
        if body.count("**") % 2:
            bad.append((i, body.count("**")))
    return bad


def build_ledger(defs_by_iid):
    """按系列统计实有号，产出缺号清单。"""
    present = defaultdict(set)
    for iid in defs_by_iid:
        m = re.match(r"^([A-Z]{1,4})(\d{1,3})([a-z]?)$", iid)
        if m and m.group(3) == "":
            present[m.group(1)].add(int(m.group(2)))
    ledger = {}
    for series, nums in present.items():
        mx = max(nums)
        gaps = [i for i in range(1, mx + 1) if i not in nums]
        ledger[series] = {"have": sorted(nums), "max": mx, "gaps": gaps}
    return ledger


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--files", default="docs/superpowers/requirements.md,docs/superpowers/requirements-frontend.md")
    ap.add_argument("--extra-dir", default="docs/superpowers/requirements", help="自动纳入该目录下全部 .md（§四 拆分件）")
    ap.add_argument("--series", default="")
    ap.add_argument("--out", default="")
    ap.add_argument("--dump-unresolved", action="store_true", help="输出全部悬空引用明细")
    args = ap.parse_args()

    multi, single = parse_series(args.series)
    files = [f.strip() for f in args.files.split(",") if f.strip()]
    if args.extra_dir and os.path.isdir(args.extra_dir):
        files += sorted(os.path.join(args.extra_dir, f) for f in os.listdir(args.extra_dir) if f.endswith(".md"))
        files = list(dict.fromkeys(files))

    all_refs, all_tables = [], []
    per_file_defs = defaultdict(dict)
    all_defs2 = {}
    for f in files:
        d, r, t = scan_file(f, multi, single)
        for k, v in d.items():
            per_file_defs[f][k] = v
            all_defs2.setdefault(k, []).append(v)
        all_refs += r
        all_tables += [(f,) + x for x in t]

    # 同号在多份文档中都有定义
    dup_across = {k: v for k, v in all_defs2.items() if len(v) > 1}

    ledger = build_ledger(all_defs2)
    sealed = {f"{s}{n}" for s, info in ledger.items() for n in info["gaps"]}

    unresolved = defaultdict(list)
    for iid, path, line, sect, snippet in all_refs:
        if iid in all_defs2 or iid in sealed:
            continue
        unresolved[iid].append((path, line, sect, snippet))

    # C 段拆分：跨文档编号空间（方案 §七 SE#）vs 真悬空
    cross_doc = {k: v for k, v in unresolved.items() if k.startswith("SE") and not k[2:].endswith(tuple("abcdefghijklmnopqrstuvwxyz"))}
    dangling = {k: v for k, v in unresolved.items() if k not in cross_doc}

    # 方案事件编号（SE#）引用合规：文档 §2.2 自定"引用方案事件编号时强制带「方案」前缀"
    se_ok = se_bare = 0
    se_bare_locs = []
    for f in files:
        for i, ln in enumerate(open(f, encoding="utf-8"), 1):
            if "编号口径" in ln:
                continue  # 口径声明行本身列举编号，属定义性提及
            for m in re.finditer(r"(方案\s*)?SE(\d{1,3})(?![0-9])", ln):
                if m.group(1):
                    se_ok += 1
                else:
                    se_bare += 1
                    ctx = ln[max(0, m.start() - 30):m.end() + 30].strip().replace("|", "/")
                    se_bare_locs.append((f, i, ctx))

    pipe_defects, no_tail_rows = [], []
    bold_odd = []
    for f in files:
        rp, nt = scan_pipe_defects(f)
        pipe_defects += [(f, i, s) for i, s in rp]
        no_tail_rows += [(f, i) for i in nt]
        bold_odd += [(f, i, c) for i, c in scan_bold_parity(f)]

    noise_candidates = Counter()
    for f in files:
        txt = open(f, encoding="utf-8").read()
        for m in re.finditer(r"(?<![A-Za-z0-9_])([A-Z]{2,4})(\d{1,3})(?![0-9A-Za-z_])", txt):
            p = m.group(1)
            if p in NOISE_PREFIX or p in multi:
                continue
            noise_candidates[f"{p}{m.group(2)}"] += 1

    out = []
    w = out.append
    w("# 需求文档机械层检查报告")
    w("")
    w("> 由 `scripts/review/doclint.py` 生成（可重复复算）。只含结构性事实，不含语义判断。")
    w("")
    w(f"- 输入文件：{', '.join('`%s`' % f for f in files)}")
    w(f"- 定义行总数：{sum(len(v) for v in per_file_defs.values())}（去重后 {len(all_defs2)} 个编号）")
    w(f"- 引用出现总数：{len(all_refs)}")
    w(f"- 系列白名单：多字母 {len(multi)} 个 / 单字母 {len(single)} 个")
    w("")
    w("## A. 定义分布")
    w("")
    w("| 文件 | 定义行数 |")
    w("|---|---|")
    for f in files:
        w(f"| `{f}` | {sum(1 for v in all_defs2.values() for x in v if x['file'] == f)} |")
    w("")
    w("## B. 同号在两份文档中都有定义（疑似第二事实源）")
    w("")
    if dup_across:
        w("| 编号 | 文件 / 行 / 章节 |")
        w("|---|---|")
        for k in sorted(dup_across, key=lambda s: (re.match(r'[A-Z]+', s).group(0), int(re.search(r'\d+', s).group(0)))):
            locs = "；".join(f"`{v['file'].split('/')[-1]}` L{v['line']+1}（{v['section']}）" for v in dup_across[k])
            w(f"| {k} | {locs} |")
    else:
        w("无。")
    w("")
    w("## C1. 真悬空引用（不在 定义 ∪ 封存 集合内，且不属跨文档编号空间）")
    w("")
    if dangling:
        w(f"共 {len(dangling)} 个编号、{sum(len(v) for v in dangling.values())} 处：")
        w("")
        w("| 编号 | 次数 | 出处 |")
        w("|---|---|---|")
        for k in sorted(dangling, key=lambda s: (-len(dangling[s]), s)):
            locs = "；".join(f"`{p.split('/')[-1]}` L{l+1}" for p, l, _, _ in dangling[k][:4])
            more = f" 等 {len(dangling[k])} 处" if len(dangling[k]) > 4 else ""
            w(f"| {k} | {len(dangling[k])} | {locs}{more} |")
    else:
        w("无。")
    w("")
    w("## C2. 跨文档编号空间引用（本文件不定义，需按 §2.2 口径说明判定）")
    w("")
    if cross_doc:
        w(f"共 {len(cross_doc)} 个编号、{sum(len(v) for v in cross_doc.values())} 处（方案 §七 事件编号）；")
        w("本文件 §2.2 自定「引用方案事件编号时强制带『方案』前缀」，裸引用处数见 G 段。")
        w("")
        w("| 编号 | 次数 | 出处（前 4 处） |")
        w("|---|---|---|")
        for k in sorted(cross_doc, key=lambda s: int(s[2:])):
            locs = "；".join(f"`{p.split('/')[-1]}` L{l+1}" for p, l, _, _ in cross_doc[k][:4])
            w(f"| {k} | {len(cross_doc[k])} | {locs} |")
    else:
        w("无。")
    w("")
    w("## D. 表格列数不一致的块")
    w("")
    if all_tables:
        w("| 文件 | 行范围 | 列数分布 |")
        w("|---|---|---|")
        for f, a, b, cnt in all_tables:
            w(f"| `{f.split('/')[-1]}` | L{a}–L{b} | {dict(cnt)} |")
    else:
        w("无。")
    w("")
    w("## D2. 单元格内裸竖线（未转义 `|` 出现在行内代码段，渲染会多出一列）")
    w("")
    if pipe_defects:
        w("| 文件 | 行 | 代码段 |")
        w("|---|---|---|")
        for f, i, snip in pipe_defects:
            w(f"| `{f.split('/')[-1]}` | L{i} | `{snip}` |")
    else:
        w("无。")
    w("")
    w("## D3. 行尾缺闭合竖线（GFM 可正常渲染，属格式不齐）")
    w("")
    if no_tail_rows:
        w("行号：" + "、".join(f"`{f.split('/')[-1]}` L{i}" for f, i in no_tail_rows[:40])
          + (f"（另有 {len(no_tail_rows)-40} 处）" if len(no_tail_rows) > 40 else ""))
    else:
        w("无。")
    w("")
    w("## D4. 表格行内加粗标记未闭合（剔除行内代码段后 `**` 计数为奇数；只报告，不影响退出码）")
    w("")
    if bold_odd:
        w("行号（括号内为该行的 `**` 计数）："
          + "、".join(f"`{f.split('/')[-1]}` L{i}({c})" for f, i, c in bold_odd[:40])
          + (f"（另有 {len(bold_odd)-40} 处）" if len(bold_odd) > 40 else ""))
    else:
        w("无。")
    w("")
    w("## E. 缺号台账（各系列）")
    w("")
    w("| 系列 | 实有 | 号域 | 缺号 | 封存原因 |")
    w("|---|---|---|---|---|")
    for s in sorted(ledger, key=lambda x: (-len(ledger[x]["gaps"]), x)):
        info = ledger[s]
        gaps = info["gaps"]
        reasons = "；".join(f"{s}{g}：{SEALED_REASON.get(f'{s}{g}', '待考')}" for g in gaps) if gaps else "—"
        w(f"| {s} | {len(info['have'])} | 1–{info['max']} | {', '.join(f'{s}{g}' for g in gaps) if gaps else '无'} | {reasons} |")
    w("")
    w("## F. 未登记前缀（形似编号，前缀不在白名单）")
    w("")
    if noise_candidates:
        w("| 候选 | 次数 |")
        w("|---|---|")
        for k, c in noise_candidates.most_common(30):
            w(f"| {k} | {c} |")
    else:
        w("无。")
    w("")

    w("## H. 交叉一致性（关系型不变量；从回归脚本并入，2026-09-13）")
    w("")
    texts_all = {f: open(f, encoding="utf-8").read() for f in files}
    texts_all_str = "\n".join(texts_all.values())
    main_txt = texts_all.get("docs/superpowers/requirements.md", "")
    # H1 通知集合 ↔ N12 列举
    notif_set = sorted({int(m.group(1)) for m in re.finditer(r'(?<!\]\()#(\d{1,2})(?![\d\-])', texts_all_str)})
    m12 = re.search(r'^\| N12 \|.*$', texts_all_str, re.M)
    n12_set = sorted({int(x) for x in re.findall(r'#(\d{1,2})', m12.group(0))}) if m12 else []
    w(f"- **H1 通知集合 ↔ N12 列举：** 全域 {len(notif_set)} 个 {notif_set}；N12 列举 {len(n12_set)} 个 → "
      f"{'一致' if notif_set == n12_set else '**不一致（需处置）**'}")
    # H2 事件名全部登记 §2.2
    s22 = ""
    if '### 2.2' in main_txt:
        s22 = main_txt[main_txt.index('### 2.2'):main_txt.index('## 三、', main_txt.index('### 2.2'))]
    ev = {m.group(1) for m in re.finditer(r'`([a-z][a-z0-9_]*(?:\.[a-z0-9_]+)+)`', texts_all_str)
          if re.match(r'^(order|sourcing|user|payment|coupon)\.', m.group(1))}
    ev_missing = sorted(e for e in ev if e not in s22)
    w(f"- **H2 事件名全部登记 §2.2：** 事件名 {len(ev)} 个，未登记 {len(ev_missing)} 个"
      + (f" → **{ev_missing[:6]}**" if ev_missing else " → 通过"))
    # H3 topic 规范集 + 否定语境
    CANON = {'order-events', 'sourcing-events', 'user-events', 'payment-events', 'coupon-events'}
    topics = set(re.findall(r'`([a-z]+-events)`', texts_all_str))
    extra_bad = sorted({t for t in topics - CANON for ln in texts_all_str.split('\n')
                        if t in ln and not re.search(r'无|不发布|不存在|不接|不订阅', ln)})
    w(f"- **H3 topic 集合：** 规范 {len(topics & CANON)}/5；非规范名越界 {len(extra_bad)} 个"
      + (f" → **{extra_bad}**" if extra_bad else " → 通过（非规范名仅出现在否定语境）"))
    # H4 §九 端点行结构 + 计数（计数只报告，不断言）
    if '## 九、' in main_txt:
        sec9 = main_txt.split('## 九、')[1].replace('\\|', '\x00')
        rows = [l for l in sec9.split('\n') if l.startswith('|') and not re.match(r'^\|\s*-+', l)]
        rows = [l for l in rows if len(l.split('|')[1:-1]) == 5 and l.split('|')[1].strip() not in ('方法', '')]
        bad_role = [l for l in rows if not l.split('|')[4].strip() or l.split('|')[4].strip() in ('—', '-')]
        w(f"- **H4 §九 端点表结构：** 端点行 {len(rows)}（基线 111 = 2026-10-01 SPU-SKU 重构后校正，仅供对照）；五列完整；角色列空值 {len(bad_role)} 行"
          + (f" → **需查**" if len(bad_role) > 1 else " → 通过（允许 gateway 通配行）"))
    # H5 通道声明合计 = 通知数
    chan = 1
    for tag, pat in (('N13', r'\| N13 \|.*?(\d+) 条'), ('N14', r'\| N14 \|.*?(\d+) 条'), ('N15', r'\| N15 \|.*?(\d+) 条')):
        m = re.search(pat, texts_all_str)
        chan += int(m.group(1)) if m else 0
    w(f"- **H5 通道声明合计：** #1 + N13/N14/N15 = {chan}；通知集合 {len(notif_set)} → "
      f"{'一致' if chan == len(notif_set) else '**不一致（需处置）**'}")
    # H6 状态机与错误码
    sm = [t for t, p in {'OR1': r'\| OR1 \|', 'PAY16': r'\| PAY16 \|', 'CT5': r'\| CT5 \|',
                         'S14': r'\| S14 \|', 'G4': r'\| G4 \|', 'GC36': r'\| GC36 \|'}.items()
          if not re.search(p, texts_all_str)]
    ec = [i for i in range(1, 11) if not re.search(rf'\| E{i} \|', texts_all_str)]
    w(f"- **H6 状态机 6 处 / 错误码 E1–E10：** 缺失状态机 {sm or '无'}；缺失错误码 {ec or '无'}")
    # H7 口径基线存在 + 无冲突反例
    need = {'8 服务': r'8 服务', '6 角色': r'6 角色', '10 状态': r'10 状态', '19 条通知': r'19 条通知',
            '5 topic': r'5 个 topic|5 个（Kafka ）?topic', '6 MySQL+1 Mongo': r'6 个 MySQL 库 \+ 1 MongoDB'}
    miss = [k for k, p in need.items() if not re.search(p, texts_all_str)]
    bad = [k for k, p in {'9 服务': r'9 服务', '9 状态': r'9 状态', '20 条通知': r'20 条通知'}.items()
           if re.search(p, texts_all_str)]
    w(f"- **H7 口径基线：** 缺失 {miss or '无'}；冲突反例 {bad or '无'}")
    h_fail = bool(ev_missing or extra_bad or chan != len(notif_set) or notif_set != n12_set
                  or miss or bad or len([x for x in sm if x]) or ec)
    w("")
    w(f"**H 段结论：** {'全部关系型不变量成立' if not h_fail else '存在需处置项（见上）'}")
    w("")
    w("## G. 方案事件编号（SE#）引用合规（依据文档 §2.2 自定规则）")
    w("")
    w(f"- 带「方案」前缀（合规）：{se_ok} 处")
    w(f"- 裸引用（违反自定规则）：{se_bare} 处")
    w("")
    if se_bare_locs:
        w("| 文件 | 行 | 原文（截断） |")
        w("|---|---|---|")
        for f, i, snip in se_bare_locs[:40]:
            w(f"| `{f.split('/')[-1]}` | L{i} | {snip} |")
        if len(se_bare_locs) > 40:
            w(f"| … | | 另有 {len(se_bare_locs)-40} 处 |")
    w("")
    if args.dump_unresolved and unresolved:
        w("## H. 悬空引用明细")
        w("")
        for k in sorted(unresolved):
            for p, l, sect, snip in unresolved[k]:
                w(f"- **{k}** `{p}` L{l+1}（{sect}）：{snip}")
        w("")

    text = "\n".join(out) + "\n"
    if args.out:
        open(args.out, "w", encoding="utf-8").write(text)
        print(f"报告已写入 {args.out}")
        print(f"摘要：定义 {len(all_defs2)} / 引用 {len(all_refs)} / 悬空 {len(unresolved)} / 表格异常 {len(all_tables)} / 缺号 {sum(len(v['gaps']) for v in ledger.values())}")
    else:
        print(text)
    return 1 if (dangling or pipe_defects or dup_across or locals().get('h_fail')) else 0


if __name__ == "__main__":
    sys.exit(main())
