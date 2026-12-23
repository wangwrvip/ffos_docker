"""`doc-kit flow`：任务开始 / 检查 / 收尾的轻量流程。

职责：
- `flow start`：记录当前任务（`.doc-kit/flow.json`）并把进度记忆的「正在执行」
  切到本任务；任务优先从 `任务列表/index.md` 的导航表发现，找不到再回落旧
  `tasks/*.md`；
- `flow check`：按映射表检查产物是否在该在的地方（「正在执行」指向、追溯链、
  模块修改日志、测试设计、测试记录、测试报告、「已执行」），只做确定性判断；
- `flow close`：先跑检查，强项通过后写一条「已执行」骨架并删除状态；
- `flow context`：按代码路径查该模块的需求 / 设计 / 用例 / 审核文档。

不负责：判断文档内容质量（交给 `doc-kit-audit`）、阻断写入（钩子仍 fail-open）、
替代 `doc_lint.py` 的结构规则。所有路径、章节名与表头都从语言剖面取，不写死中文。

用法：

    python3 tools/doc_kit/doc_flow.py start [--task N] [--target DIR]
    python3 tools/doc_kit/doc_flow.py check [--task N] [--json] [--strict]
    python3 tools/doc_kit/doc_flow.py close [--task N]
    python3 tools/doc_kit/doc_flow.py context <路径> [--json] [--target DIR]
    python3 tools/doc_kit/doc_flow.py archive [--apply] [--target DIR]
"""
from __future__ import annotations

import argparse
import datetime
import json
import os
import posixpath
import re
import sys
import time

sys.dont_write_bytecode = True       # 不往目标项目里写 __pycache__
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import doc_common  # noqa: E402
import doc_lint    # noqa: E402
import messages    # noqa: E402

STATE_REL = ".doc-kit/flow.json"     # 当前任务状态（相对项目根，入库共享）
STATE_VERSION = 1

_DATE_RE = re.compile(r"\b(\d{4}-\d{2}-\d{2})\b")
_H2_RE = re.compile(r"(?m)^##\s+(.+?)\s*$")
_H1_RE = re.compile(r"(?m)^#\s+(.+?)\s*$")
# 进度条目 / 归档里引用任务编号的边界：避免把 TASK-0010 截成 TASK-001。
_TASK_ID_RE = re.compile(r"(?<![A-Za-z0-9])TASK-(\d{3,})(?![A-Za-z0-9])")
# Markdown 行内链接：保留前后文与可选标题，只改相对路径部分。
_MD_LINK_RE = re.compile(r"(\]\(\s*)(<[^>]*>|[^)\s]+)([^)]*\))")


# ---------------------------------------------------------------------------
# 基础读写
# ---------------------------------------------------------------------------

def project_root(target: str) -> str:
    """把命令行给的目录转成绝对路径。"""
    return os.path.realpath(os.path.abspath(target))


def load_config(root: str) -> dict:
    """读项目配置；配置损坏时抛 ConfigError，由调用方转成退出码 2。"""
    return doc_common.load_config(root)


def language(config: dict) -> str:
    return doc_common.language_of(config)


def docs_root(root: str, config: dict) -> str:
    return doc_common.docs_root(root, config)


def read_text(path: str):
    """读 UTF-8 文本；不存在或读不出返回 None。"""
    try:
        with open(path, "r", encoding="utf-8") as fh:
            return fh.read()
    except (OSError, UnicodeDecodeError):
        return None


def write_text_atomic(path: str, text: str) -> None:
    """原子写：先写同目录临时文件再 os.replace，避免半截文件。"""
    directory = os.path.dirname(path)
    if directory:
        os.makedirs(directory, exist_ok=True)
    temp = path + ".tmp"
    with open(temp, "w", encoding="utf-8", newline="\n") as fh:
        fh.write(text)
    os.replace(temp, path)


def state_path(root: str) -> str:
    return os.path.join(root, *STATE_REL.split("/"))


def load_state(root: str):
    """读 `.doc-kit/flow.json`；不存在或不可解析返回 None。"""
    raw = read_text(state_path(root))
    if raw is None:
        return None
    try:
        data = json.loads(raw)
    except ValueError:
        return None
    return data if isinstance(data, dict) else None


def save_state(root: str, state: dict) -> None:
    write_text_atomic(state_path(root), json.dumps(state, ensure_ascii=False, indent=2) + "\n")


def clear_state(root: str) -> None:
    try:
        os.remove(state_path(root))
    except OSError:
        pass


# ---------------------------------------------------------------------------
# 任务发现与进度记忆
# ---------------------------------------------------------------------------

# 追溯链用到的 link 键；顺序固定，输出与检查都按这个顺序。
_LINK_KEYS = ("requirement", "design", "test_case", "review", "plan")

_LINK_KIND_KEYS = {
    "requirement": "flow.progress.kind.requirement",
    "design": "flow.progress.kind.design",
    "test_case": "flow.progress.kind.test_case",
    "review": "flow.progress.kind.review",
    "plan": "flow.progress.kind.plan",
}


def _cells(line: str) -> list:
    """把一行 Markdown 表格拆成单元格；去掉首尾的 `|` 与每格空白。"""
    return [cell.strip() for cell in line.strip().strip("|").split("|")]


def _separator_row(line: str) -> bool:
    """判断一行是否是 Markdown 表格的分隔线（只含 -、: 与空格）。"""
    cells = _cells(line)
    return bool(cells) and all(set(cell) <= set("-: ") for cell in cells)


def _registry_blocks(text: str, number_header: str, title_header: str, link_headers=()):
    """解析任务导航表，返回 [(表头, [(行下标, 单元格, 原行), ...]), ...]。

    行下标从 0 起，对应 `text.splitlines()` 的行；原行保留 Markdown 原文，
    供归档时整行搬移与改写链接。表头选择规则与 `_registry_rows` 相同：优先
    带关联列的表，没有时才退回只含编号 / 标题的表。
    """
    lines = doc_lint.strip_code(text or "").splitlines()
    raw_lines = (text or "").splitlines()
    blocks = []
    index = 0
    while index + 1 < len(lines):
        header = lines[index].strip()
        if header.startswith("|") and _separator_row(lines[index + 1]):
            headers = _cells(header)
            if {number_header, title_header} <= set(headers):
                rows = []
                index += 2
                while index < len(lines) and lines[index].strip().startswith("|"):
                    if not _separator_row(lines[index]):
                        raw = raw_lines[index] if index < len(raw_lines) else lines[index]
                        rows.append((index, _cells(lines[index]), raw))
                    index += 1
                blocks.append((headers, rows))
                continue
        index += 1
    if not blocks:
        return []
    linked = [block for block in blocks if set(link_headers) & set(block[0])]
    return linked or blocks


def _registry_rows(text: str, number_header: str, title_header: str, link_headers=()):
    """解析任务导航表，返回 [(表头, 数据行), ...]。

    只认表头同时含编号列与标题列的表格；表头行是 `|` 开头、下一行是分隔线
    的那一行。若存在带关联列（需求 / 设计 / 用例 / 审核 / 计划）的表，只解析
    这些表；否则退回解析所有候选表。这样「历史原文」等只含编号 / 标题的表格
    不会被当成主登记表，也不会制造重复编号。列名由语言剖面给出。多个表按
    出现顺序返回，数据行跳过表头与分隔线。
    """
    return [(headers, cells)
            for headers, rows in _registry_blocks(
                text, number_header, title_header, link_headers)
            for _index, cells, _raw in rows]


def _task_number(value: str):
    """从编号单元格取整数：只接受 `TASK-001`、`TASK-1`、`1`；其他返回 None。"""
    match = re.fullmatch(r"(?i)(?:TASK[-\s]*)?0*(\d+)\s*", (value or "").strip())
    return int(match.group(1)) if match else None


def _cell_target(cell: str, base_rel: str, empty_cells) -> str:
    """把关联单元格归一成相对文档根的路径。

    支持 `[文字](路径)` 与反引号 / 纯文本路径。纯文本路径按文档根解析；
    Markdown 链接按登记表所在目录解析（`./`、`../`），因此从 `任务列表/`
    指回文档根要写 `../`；以 `/` 开头视为文档根绝对路径。锚点 `#...` 会被
    去掉，只保留文件部分参与存在性检查。空、`—`、`无`、`TBD` 与外链返回空串。
    `empty_cells` 由语言剖面给出，兼容中文的「无」与英文的 none。
    """
    cell = (cell or "").strip()
    if not cell:
        return ""
    match = re.search(r"\]\(\s*([^)]+?)\s*\)", cell)
    target = match.group(1) if match else cell
    is_markdown_link = match is not None
    target = target.strip().strip("`").strip()
    # 锚点不参与文件存在性判断；`#section` 这种纯锚点视为没有目标。
    target = target.split("#", 1)[0].strip()
    if target.lower() in empty_cells:
        return ""
    if re.match(r"(?i)^(?:[a-z][a-z0-9+.-]*://|mailto:)", target) or target.startswith("#"):
        return ""
    if target.startswith("/"):
        return posixpath.normpath(target.lstrip("/"))
    if is_markdown_link or target.startswith("./") or target.startswith("../"):
        # Markdown 链接按登记表所在目录解析（相对文档根）；纯文本路径按文档根解析。
        return posixpath.normpath(posixpath.join(posixpath.dirname(base_rel), target))
    return posixpath.normpath(target)


def _task_shards(root: str, config: dict):
    """任务索引的分片列表：主索引在前，归档 `*.md` 按文件名排序在后。

    归档目录不存在或读不出时只返回主索引，老项目行为不变。返回
    `[(相对文档根的路径, 绝对路径), ...]`。
    """
    prof = doc_common.profile(language(config))
    base = docs_root(root, config)
    shards = [(prof["task_index"],
               os.path.join(base, *prof["task_index"].split("/")))]
    archive_rel = prof["task_archive_dir"]
    archive_dir = os.path.join(base, *archive_rel.split("/"))
    try:
        names = sorted(name for name in os.listdir(archive_dir)
                       if name.endswith(".md"))
    except OSError:
        names = []
    for name in names:
        shards.append((archive_rel + "/" + name,
                       os.path.join(archive_dir, name)))
    return shards


def _registry_candidates(root: str, config: dict):
    """解析主索引与归档分片，返回 (candidates, duplicates, prof)。

    `candidates` 的键是 TASK 编号，值是 `(values, rel, path)`。主索引在前，
    同一编号以主索引为准；只有同一个文件内重复才加入 `duplicates`。
    """
    prof = doc_common.profile(language(config))
    headers_to_keys = {header: key for key, header in prof["task_registry_headers"].items()}
    registry_headers = prof["task_registry_headers"]
    link_headers = tuple(registry_headers[key]
                         for key in ("requirement", "design", "test_case", "review", "plan"))
    candidates = {}
    duplicates = set()
    for rel, path in _task_shards(root, config):
        for headers, cells in _registry_rows(
                read_text(path) or "",
                registry_headers["number"],
                registry_headers["title"],
                link_headers):
            values = {}
            for header, cell in zip(headers, cells):
                key = headers_to_keys.get(header)
                if key:
                    values[key] = cell
            task_number = _task_number(values.get("number", ""))
            title = values.get("title", "").strip()
            if task_number is None or not title:
                continue
            if task_number in candidates:
                # 主索引优先：归档副本静默跳过；只有同一文件内重复才告警。
                if candidates[task_number][1] == rel:
                    duplicates.add(task_number)
                continue
            candidates[task_number] = (values, rel, path)
    return candidates, duplicates, prof


_TASK_TIERS = ("tweak", "native", "full", "hotfix")
_DEFAULT_TIER = "full"
_TASK_TABLE_ORDER = ("number", "title", "requirement", "design", "test_case",
                     "review", "module", "status", "tier", "plan")
_OLD_TASK_TABLE_ORDER = ("number", "title", "requirement", "design", "test_case",
                         "review", "module", "status", "plan")


def _normalize_tier(value):
    """把档位单元格归一成 (档位, 是否有效)；空值按 full，非法值回落 full。"""
    raw = (value or "").strip().lower()
    if not raw:
        return _DEFAULT_TIER, True
    if raw in _TASK_TIERS:
        return raw, True
    return _DEFAULT_TIER, False


def _task_dict(number: int, values: dict, rel: str, path: str, prof: dict) -> dict:
    """把登记表一行转成任务字典（保持 discover_task 的返回形状）。"""
    empty_cells = set(cell.lower() for cell in prof["empty_link_cells"])
    links = {key: _cell_target(values.get(key, ""), rel, empty_cells)
             for key in _LINK_KEYS}
    tier_raw = values.get("tier", "").strip()
    tier, tier_valid = _normalize_tier(tier_raw)
    return {"number": number, "name": values["title"].strip(),
            "file": "TASK-%03d" % number, "rel": rel, "path": path,
            "kind": "registry", "links": links,
            "module": values.get("module", "").strip(),
            "status": values.get("status", "").strip(),
            "tier": tier, "tier_valid": tier_valid, "tier_raw": tier_raw}


def _all_registry_tasks(root: str, config: dict) -> list:
    """按编号升序返回主索引与归档里的全部任务。"""
    candidates, _duplicates, prof = _registry_candidates(root, config)
    return [_task_dict(number, values, rel, path, prof)
            for number, (values, rel, path) in sorted(candidates.items())]


def _task_from_registry(root: str, config: dict, number=None):
    """从任务索引（主索引 + 归档分片）取任务；没有命中返回 None。"""
    candidates, duplicates, prof = _registry_candidates(root, config)
    if not candidates:
        return None
    chosen = int(number) if number is not None else max(candidates)
    if chosen not in candidates:
        return None
    values, rel, path = candidates[chosen]
    task = _task_dict(chosen, values, rel, path, prof)
    task["duplicates"] = sorted(duplicates)
    return task


def discover_task(root: str, config: dict, number=None):
    """找当前任务：先查任务导航表，找不到再回落旧的任务文档。

    登记表命中时返回 `kind="registry"`，任务事实在 `任务列表/index.md`，
    `links` 带需求 / 设计 / 用例 / 审核 / 计划路径；旧任务文档返回
    `kind="legacy"`，保持原有行为。不给 number 时取编号最大的一个；给了
    number 必须精确命中，找不到返回 None。
    """
    task = _task_from_registry(root, config, number)
    if task is not None:
        return task

    prof = doc_common.profile(language(config))
    directory = os.path.join(docs_root(root, config), *prof["task_dir"].split("/"))
    suffix = prof["task_suffix"]
    found = {}
    try:
        names = os.listdir(directory)
    except OSError:
        return None
    for name in names:
        if not name.endswith(suffix):
            continue
        head = name[: -len(suffix)]
        if "." not in head:
            continue
        prefix, title = head.split(".", 1)
        if not prefix.isdigit():
            continue
        found[int(prefix)] = (name, title)
    if not found:
        return None
    chosen = int(number) if number is not None else max(found)
    if chosen not in found:
        return None
    name, title = found[chosen]
    rel = prof["task_dir"] + "/" + name
    return {"number": chosen, "name": title, "file": name, "rel": rel,
            "path": os.path.join(directory, name), "kind": "legacy",
            "links": {key: "" for key in _LINK_KEYS}, "duplicates": [],
            "module": "", "status": "", "tier": _DEFAULT_TIER,
            "tier_valid": True, "tier_raw": ""}


def task_title(task: dict, text: str) -> str:
    """从任务文档 H1 取标题，去掉「任务 N：」前缀；取不到就用文件名里的名称。"""
    match = _H1_RE.search(text or "")
    if match:
        title = match.group(1).strip()
        title = re.sub(r"^(?:任务|Task)\s*\d+\s*[：:]\s*", "", title)
        if title:
            return title
    return task["name"]


def section(text: str, title: str):
    """取 `## <title>` 到下一个二级标题之间的正文；没有该章节返回 None。"""
    match = re.search(r"(?m)^##\s+%s\s*$" % re.escape(title), text or "")
    if not match:
        return None
    rest = text[match.end():]
    nxt = re.search(r"(?m)^##\s+", rest)
    return rest[: nxt.start()] if nxt else rest


def progress_path(root: str, config: dict) -> str:
    prof = doc_common.profile(language(config))
    return os.path.join(docs_root(root, config), *prof["memory_progress"].split("/"))


def replace_progress_section(root: str, config: dict, title: str, body: str) -> bool:
    """把进度记忆里某个二级章节的正文换成 body；章节不存在时不写。"""
    path = progress_path(root, config)
    text = read_text(path)
    if text is None:
        return False
    match = re.search(r"(?m)^##\s+%s\s*$" % re.escape(title), text)
    if not match:
        return False
    rest = text[match.end():]
    nxt = re.search(r"(?m)^##\s+", rest)
    tail = rest[nxt.start():] if nxt else ""
    new_text = text[: match.end()] + "\n\n" + body.rstrip("\n") + "\n\n" + tail
    write_text_atomic(path, new_text)
    return True


def _entry_date_from_header(line: str, prof: dict):
    """从进度条目首行取 YYYY-MM-DD 日期字符串；不匹配任何条目正则时返回 None。"""
    for regex in prof["progress_entry_res"]:
        match = regex.match(line)
        if match:
            return match.group(2)
    return None


def _parse_iso_date(value):
    """把 YYYY-MM-DD 字符串转成 date；非法或空返回 None。"""
    if not value:
        return None
    try:
        return datetime.date(int(value[0:4]), int(value[5:7]), int(value[8:10]))
    except (ValueError, IndexError):
        return None


def _coerce_date(value=None):
    """把 date / 字符串 / None 统一成 date；None 取本地今天。"""
    if isinstance(value, datetime.datetime):
        return value.date()
    if isinstance(value, datetime.date):
        return value
    if isinstance(value, str):
        parsed = _parse_iso_date(value)
        if parsed is not None:
            return parsed
    return datetime.date.today()


def _progress_archive_shards(root: str, config: dict):
    """进度记忆的分片列表：主文件在前，归档 `进度记忆-*.md` 按文件名排序在后。

    返回 `[(相对文档根的路径, 绝对路径), ...]`；归档目录不存在时只返回主文件。
    """
    prof = doc_common.profile(language(config))
    base = docs_root(root, config)
    shards = [(prof["memory_progress"],
               os.path.join(base, *prof["memory_progress"].split("/")))]
    archive_rel = prof["progress_archive_dir"]
    archive_dir = os.path.join(base, *archive_rel.split("/"))
    prefix = prof["progress_archive_prefix"]
    try:
        names = sorted(name for name in os.listdir(archive_dir)
                       if name.startswith(prefix) and name.endswith(".md"))
    except OSError:
        names = []
    for name in names:
        shards.append((archive_rel + "/" + name, os.path.join(archive_dir, name)))
    return shards


def next_progress_number(root: str, config: dict) -> int:
    """进度记忆里下一条「已执行」条目的编号：现有最大编号 + 1。

    进度条目的编号是全局顺序（与任务编号无关），必须接着现有最大编号，
    否则会撞号并被 M05 判成重复。扫描范围包含主文件与 `记忆/归档/` 的
    进度记忆分片，归档旧条目后编号仍要继续递增。
    """
    prof = doc_common.profile(language(config))
    numbers = [0]
    for _rel, path in _progress_archive_shards(root, config):
        text = read_text(path) or ""
        for line in text.splitlines():
            for regex in prof["progress_entry_res"]:
                match = regex.match(line)
                if match:
                    numbers.append(int(match.group(1)))
                    break
    return max(numbers) + 1


def insert_progress_entry(root: str, config: dict, entry: str) -> bool:
    """把一条条目插到「已执行」章节正文的最前面。"""
    path = progress_path(root, config)
    text = read_text(path)
    if text is None:
        return False
    title = doc_common.profile(language(config))["progress_chapters"][2]
    match = re.search(r"(?m)^##\s+%s\s*$" % re.escape(title), text)
    if not match:
        return False
    rest = text[match.end():]
    nxt = re.search(r"(?m)^##\s+", rest)
    head, tail = (rest[: nxt.start()], rest[nxt.start():]) if nxt else (rest, "")
    # 章节正文可能以空行开头；统一规范成「标题 → 空行 → 新条目 → 空行 →
    # 旧条目 → 空行 → 下一个二级标题」，避免 close 一次多一空行。
    new_text = text[: match.end()] + "\n\n" + entry.rstrip("\n") + "\n"
    if head.strip():
        new_text += "\n" + head.strip("\n") + "\n"
    new_text += "\n" + tail if tail else ""
    write_text_atomic(path, new_text)
    return True


# ---------------------------------------------------------------------------
# 归档：任务索引与进度记忆按阈值移入分片文件
# ---------------------------------------------------------------------------

def _rebase_markdown_links(text: str, old_dir: str, new_dir: str) -> str:
    """把 Markdown 行内链接的相对目标从 old_dir 改到 new_dir（均相对文档根）。

    归档文件比主文件多一层目录，原来相对 `任务列表/` 或 `记忆/` 的链接必须
    改写成相对 `归档/` 的路径，否则移动后链接失效（doc_lint L01 会报错）。
    外链、站内绝对路径、纯锚点与无路径链接保持原样。
    """
    def replace(match):
        prefix, target, suffix = match.groups()
        bracketed = target.startswith("<") and target.endswith(">")
        raw_target = target[1:-1] if bracketed else target
        if (not raw_target or raw_target.startswith(("/", "#"))
                or re.match(r"(?i)^[a-z][a-z0-9+.-]*:", raw_target)):
            return match.group(0)
        path_part, sep, anchor = raw_target.partition("#")
        resolved = posixpath.normpath(posixpath.join(old_dir, path_part))
        new_path = posixpath.relpath(resolved, new_dir or ".")
        new_target = new_path + (sep + anchor if sep else "")
        if bracketed:
            new_target = "<" + new_target + ">"
        return prefix + new_target + suffix
    return _MD_LINK_RE.sub(replace, text)


def _update_archive_section(path: str, heading: str, bullets: list) -> None:
    """在主文件末尾维护一个「归档」二级章节，列出归档分片的相对链接。

    主索引 / 进度记忆只在有归档文件时才有这个章节；已存在时原地替换该章
    正文，保证同一文件反复归档时链接不重复（也让 doc_lint I01 从主入口
    可达归档分片）。
    """
    text = read_text(path)
    if text is None:
        return
    section_lines = ["## " + heading, ""] + list(bullets)
    lines = text.splitlines()
    start = None
    for index, line in enumerate(lines):
        match = re.match(r"^##\s+(.+?)\s*$", line)
        if match and match.group(1) == heading:
            start = index
            break
    if start is None:
        while lines and not lines[-1].strip():
            lines.pop()
        if lines:
            lines.append("")
        lines.extend(section_lines)
    else:
        end = len(lines)
        for index in range(start + 1, len(lines)):
            if re.match(r"^##\s+", lines[index]):
                end = index
                break
        replacement = list(section_lines)
        if end < len(lines):
            replacement.append("")
        lines[start:end] = replacement
    write_text_atomic(path, "\n".join(lines).rstrip("\n") + "\n")


def _archive_dir_names(directory: str, prefix: str = ""):
    """列出归档目录里的 `.md` 文件名（可按前缀过滤），不存在时返回空列表。"""
    try:
        return sorted(name for name in os.listdir(directory)
                      if name.endswith(".md")
                      and (not prefix or name.startswith(prefix)))
    except OSError:
        return []


def _task_completion_dates(root: str, config: dict) -> dict:
    """从进度记忆（主文件 + 归档分片）推断每个 TASK 的最近完成日期。

    进度条目首行带日期；条目正文里出现的 `TASK-xxx` 都归属该条目的日期，
    同一任务多条记录取最近一次。取不到日期的任务不出现在返回字典里，归档
    时只按数量阈值处理。返回 `{任务编号: datetime.date}`。
    """
    prof = doc_common.profile(language(config))
    lang = language(config)
    dates = {}
    for _rel, path in _progress_archive_shards(root, config):
        text = read_text(path) or ""
        if not text:
            continue
        lines = text.splitlines()
        for _number, _old, start, end in doc_lint.progress_entries(text, prof, lang):
            if start < 1 or start > len(lines):
                continue
            date_str = _entry_date_from_header(lines[start - 1], prof)
            parsed = _parse_iso_date(date_str)
            if parsed is None:
                continue
            block = "\n".join(lines[start - 1:end])
            for match in _TASK_ID_RE.finditer(block):
                task_number = int(match.group(1))
                if task_number not in dates or parsed > dates[task_number]:
                    dates[task_number] = parsed
    return dates


def _task_rows_with_lines(text: str, prof: dict) -> list:
    """解析主索引的登记表数据行，保留行下标与原始 Markdown 行。

    `_registry_blocks` 只会选带关联列的登记表（或退回只含编号 / 标题的表）；
    这里把需要归档的列转成语义键字典，供阈值判断使用。
    """
    reg = prof["task_registry_headers"]
    headers_to_keys = {header: key for key, header in reg.items()}
    link_headers = tuple(reg[key] for key in
                         ("requirement", "design", "test_case", "review", "plan"))
    rows = []
    for headers, data_rows in _registry_blocks(
            text, reg["number"], reg["title"], link_headers):
        for line_index, cells, raw in data_rows:
            values = {}
            for header, cell in zip(headers, cells):
                key = headers_to_keys.get(header)
                if key:
                    values[key] = cell
            number = _task_number(values.get("number", ""))
            title = values.get("title", "").strip()
            if number is None or not title:
                continue
            rows.append({"number": number, "line_index": line_index,
                         "raw": raw, "values": values})
    return rows


def task_archive_plan(root: str, config: dict, today=None) -> dict:
    """计算任务索引归档计划（只读）。

    触发条件（任一满足即归档，且只归档「已完成」状态的任务）：
    - 时间：进度记忆能查到该任务最近完成日期，且早于今天往前
      `limits.task_archive_days`（默认 90）天；
    - 数量：主登记表行数超过 `limits.task_archive_keep`（默认 100）条时，
      按完成日期（未知视为最旧）与任务编号从旧到新移出，直到不超过上限。

    参数：root / config —— 项目根与完整配置
    参数：today —— 判定用日期（date 或 YYYY-MM-DD 字符串）；None 取本地今天
    返回：dict，含 `moved`（[{number, year, raw}]）、`count`、`index_path`、
          `main_text`（删掉待归档行后的新主索引文本）、`days`、`keep`
    """
    prof = doc_common.profile(language(config))
    limits = config.get("limits") or {}
    days = limits.get("task_archive_days", 90)
    keep = limits.get("task_archive_keep", 100)
    today_date = _coerce_date(today)
    index_path = os.path.join(docs_root(root, config), *prof["task_index"].split("/"))
    text = read_text(index_path)
    result = {"moved": [], "count": 0, "index_path": index_path,
              "main_text": None, "days": days, "keep": keep}
    if text is None:
        return result
    rows = _task_rows_with_lines(text, prof)
    if not rows:
        return result
    dates = _task_completion_dates(root, config)
    status_marker = prof["task_completed_status"].casefold()
    def completed(row):
        status = row["values"].get("status", "").strip().casefold()
        return status.startswith(status_marker)
    selected = set()
    cutoff = today_date - datetime.timedelta(days=days)
    for row in rows:
        if not completed(row):
            continue
        date = dates.get(row["number"])
        if date is not None and date < cutoff:
            selected.add(row["line_index"])
    remaining = len(rows) - len(selected)
    if remaining > keep:
        candidates = [row for row in rows
                      if completed(row) and row["line_index"] not in selected]
        candidates.sort(key=lambda row: (dates.get(row["number"], datetime.date.min),
                                         row["number"]))
        for row in candidates[:max(0, remaining - keep)]:
            selected.add(row["line_index"])
    moved_rows = [row for row in rows if row["line_index"] in selected]
    if not moved_rows:
        return result
    old_dir = posixpath.dirname(prof["task_index"])
    new_dir = prof["task_archive_dir"]
    moved = []
    for row in moved_rows:
        date = dates.get(row["number"])
        year = str(date.year) if date is not None else str(today_date.year)
        raw = _rebase_markdown_links(row["raw"], old_dir, new_dir)
        moved.append({"number": row["number"], "year": year,
                      "raw": _normalize_archive_row(raw)})
    lines = text.splitlines()
    new_lines = [line for index, line in enumerate(lines) if index not in selected]
    result.update({
        "moved": moved,
        "count": len(moved),
        "main_text": "\n".join(new_lines).rstrip("\n") + "\n",
    })
    return result


def _task_archive_path(root: str, config: dict, year: str) -> str:
    """某个年份的任务归档分片绝对路径：`任务列表/归档/<year>.md`。"""
    prof = doc_common.profile(language(config))
    archive_dir = os.path.join(docs_root(root, config),
                               *prof["task_archive_dir"].split("/"))
    return os.path.join(archive_dir, "%s.md" % year)


def _task_table_lines(prof: dict, include_tier: bool = True):
    """按语言剖面生成标准登记表表头与分隔行（默认 10 列，含档位）。"""
    reg = prof["task_registry_headers"]
    order = _TASK_TABLE_ORDER if include_tier else _OLD_TASK_TABLE_ORDER
    header = "| " + " | ".join(reg[key] for key in order) + " |"
    separator = "| " + " | ".join("---" for _ in order) + " |"
    return header, separator


def _normalize_archive_row(raw: str) -> str:
    """把归档行统一成 10 列：旧 9 列行补 full，空档位补 full。"""
    cells = _cells(raw)
    if len(cells) == len(_OLD_TASK_TABLE_ORDER):
        cells.insert(len(cells) - 1, _DEFAULT_TIER)
    elif len(cells) >= len(_TASK_TABLE_ORDER):
        if not cells[len(_TASK_TABLE_ORDER) - 2].strip() or cells[len(_TASK_TABLE_ORDER) - 2].strip() in ("—", "-"):
            cells[len(_TASK_TABLE_ORDER) - 2] = _DEFAULT_TIER
    else:
        return raw
    return "| " + " | ".join(cells) + " |"


def _render_task_archive(prof: dict, lang: str, year: str, rows: list,
                         today) -> str:
    """新建一个年份的任务归档分片文件。"""
    header, separator = _task_table_lines(prof)
    lines = [messages.t("flow.archive.task_heading", lang, year=year), "",
             messages.t("flow.archive.updated", lang, date=today.isoformat()), "",
             messages.t("flow.archive.nav", lang), "",
             header, separator]
    lines.extend(_normalize_archive_row(row["raw"]) for row in rows)
    return "\n".join(lines) + "\n"


def _append_task_archive_rows(text: str, rows: list, prof: dict) -> str:
    """把新归档的任务行追加到已有年份分片的登记表末尾（没有表就补一张）。

    已有分片是旧 9 列表时，先给表头与旧行补 `档位=full` 迁移成 10 列，再追加
    新行；标准 10 列表直接追加；找不到登记表就补一张标准 10 列表。
    """
    header, separator = _task_table_lines(prof)
    old_header, old_separator = _task_table_lines(prof, include_tier=False)
    expected_new = _cells(header)
    expected_old = _cells(old_header)
    lines = text.splitlines()
    insert_at = None
    index = 0
    while index + 1 < len(lines):
        line = lines[index].strip()
        if line.startswith("|") and _separator_row(lines[index + 1]):
            cells = _cells(line)
            if cells == expected_new:
                cursor = index + 2
                while cursor < len(lines) and lines[cursor].strip().startswith("|"):
                    cursor += 1
                insert_at = cursor
                break
            if cells == expected_old:
                lines[index] = header
                lines[index + 1] = separator
                cursor = index + 2
                while cursor < len(lines) and lines[cursor].strip().startswith("|"):
                    row_cells = _cells(lines[cursor])
                    if len(row_cells) == len(expected_old):
                        row_cells.insert(len(row_cells) - 1, _DEFAULT_TIER)
                    lines[cursor] = "| " + " | ".join(row_cells) + " |"
                    cursor += 1
                insert_at = cursor
                break
        index += 1
    new_rows = [_normalize_archive_row(row["raw"]) for row in rows]
    if insert_at is None:
        while lines and not lines[-1].strip():
            lines.pop()
        if lines:
            lines.append("")
        lines.extend([header, separator] + new_rows)
    else:
        lines[insert_at:insert_at] = new_rows
    return "\n".join(lines).rstrip("\n") + "\n"


def archive_tasks(root: str, config: dict, apply: bool = False,
                  today=None) -> int:
    """按阈值归档任务索引行；返回移动的总行数（dry-run 只计算不写）。"""
    plan = task_archive_plan(root, config, today=today)
    moved = plan["moved"]
    if not apply or not moved:
        return len(moved)
    lang = language(config)
    prof = doc_common.profile(lang)
    today_date = _coerce_date(today)
    write_text_atomic(plan["index_path"], plan["main_text"])
    by_year = {}
    for item in moved:
        by_year.setdefault(item["year"], []).append(item)
    for year in sorted(by_year):
        path = _task_archive_path(root, config, year)
        existing = read_text(path)
        items = by_year[year]
        if existing is None:
            text = _render_task_archive(prof, lang, year, items, today_date)
        else:
            text = _append_task_archive_rows(existing, items, prof)
        write_text_atomic(path, text)
    archive_dir = os.path.join(docs_root(root, config),
                               *prof["task_archive_dir"].split("/"))
    names = _archive_dir_names(archive_dir)
    if names:
        index_dir = posixpath.dirname(prof["task_index"])
        bullets = []
        for name in names:
            target = posixpath.relpath(
                posixpath.join(prof["task_archive_dir"], name), index_dir)
            bullets.append(messages.t("flow.archive.link", lang,
                                      name=name[:-3], target=target))
        _update_archive_section(plan["index_path"],
                                messages.t("flow.archive.section", lang),
                                bullets)
    return len(moved)


def _progress_archive_path(root: str, config: dict, year: str) -> str:
    """某个年份的进度记忆归档分片绝对路径：`记忆/归档/进度记忆-<year>.md`。"""
    prof = doc_common.profile(language(config))
    archive_dir = os.path.join(docs_root(root, config),
                               *prof["progress_archive_dir"].split("/"))
    return os.path.join(archive_dir, prof["progress_archive_prefix"] + year + ".md")


def _render_progress_archive(prof: dict, lang: str, year: str,
                             items: list) -> str:
    """新建一个年份的进度记忆归档分片文件。"""
    heading = messages.t("flow.archive.progress_heading", lang, year=year)
    note = messages.t("flow.archive.progress_note", lang,
                      main=prof["memory_progress"], year=year)
    block = "\n\n".join(item["text"] for item in items)
    return "%s\n\n%s\n\n## %s\n\n%s\n" % (
        heading, note, prof["progress_chapters"][2], block)


def _insert_progress_entries_into_archive(text: str, items: list,
                                         prof: dict) -> str:
    """把新归档的条目插到已有分片「已执行」章正文最前面（编号倒序保持）。"""
    completed = prof["progress_chapters"][2]
    lines = text.splitlines()
    heading_index = None
    for index, line in enumerate(lines):
        match = re.match(r"^##\s+(.+?)\s*$", line)
        if match and match.group(1) == completed:
            heading_index = index
            break
    block_lines = "\n\n".join(item["text"] for item in items).split("\n")
    if heading_index is None:
        while lines and not lines[-1].strip():
            lines.pop()
        if lines:
            lines.append("")
        lines.extend(["## " + completed, ""] + block_lines)
    else:
        rest = lines[heading_index + 1:]
        while rest and not rest[0].strip():
            rest = rest[1:]
        lines = (lines[:heading_index + 1] + [""] + block_lines
                 + ([""] + rest if rest else []))
    return "\n".join(lines).rstrip("\n") + "\n"


def progress_archive_plan(root: str, config: dict, keep=None, today=None) -> dict:
    """计算进度记忆归档计划（只读）。

    主文件「已执行」章保留文档顺序最前面的 `limits.progress_archive_keep`
    （默认 30）条，其余较旧条目按条目首行日期归入 `记忆/归档/进度记忆-<年份>.md`；
    移动的条目会改写其中的相对 Markdown 链接。

    返回：dict，含 `moved`（[{number, year, text}]，主文件原顺序）、`count`、
          `path`（主文件绝对路径）、`main_text`（删掉旧条目后的主文件文本）、
          `keep`
    """
    prof = doc_common.profile(language(config))
    limits = config.get("limits") or {}
    if keep is None:
        keep = limits.get("progress_archive_keep", 30)
    today_date = _coerce_date(today)
    path = progress_path(root, config)
    text = read_text(path)
    result = {"moved": [], "count": 0, "path": path, "main_text": None,
              "keep": keep, "total": 0}
    if text is None:
        return result
    lang = language(config)
    entries = doc_lint.progress_entries(text, prof, lang)
    result["total"] = len(entries)
    if len(entries) <= keep:
        return result
    lines = text.splitlines()
    old_dir = posixpath.dirname(prof["memory_progress"])
    new_dir = prof["progress_archive_dir"]
    moved = []
    for number, _old, start, end in entries[keep:]:
        block_lines = lines[start - 1:end]
        while block_lines and not block_lines[-1].strip():
            block_lines.pop()
        raw = "\n".join(block_lines)
        date_str = _entry_date_from_header(block_lines[0] if block_lines else "", prof)
        year = date_str[:4] if date_str else str(today_date.year)
        moved.append({"number": number, "year": year,
                      "text": _rebase_markdown_links(raw, old_dir, new_dir)})
    body_end = entries[-1][3]             # 1-based 末行；tail 从下一行开始
    if keep > 0:
        prefix_end = entries[keep - 1][3]
    else:
        prefix_end = entries[0][2] - 1
    new_lines = lines[:prefix_end] + lines[body_end:]
    result.update({
        "moved": moved,
        "count": len(moved),
        "main_text": "\n".join(new_lines).rstrip("\n") + "\n",
    })
    return result


def archive_progress(root: str, config: dict, apply: bool = False,
                     today=None) -> int:
    """按保留条数归档进度记忆旧条目；返回移动条数（dry-run 只计算不写）。"""
    plan = progress_archive_plan(root, config, today=today)
    moved = plan["moved"]
    if not apply or not moved:
        return len(moved)
    lang = language(config)
    prof = doc_common.profile(lang)
    by_year = {}
    for item in moved:
        by_year.setdefault(item["year"], []).append(item)
    for year in sorted(by_year):
        path = _progress_archive_path(root, config, year)
        existing = read_text(path)
        items = by_year[year]
        if existing is None:
            text = _render_progress_archive(prof, lang, year, items)
        else:
            text = _insert_progress_entries_into_archive(existing, items, prof)
        write_text_atomic(path, text)
    write_text_atomic(plan["path"], plan["main_text"])
    archive_dir = os.path.join(docs_root(root, config),
                               *prof["progress_archive_dir"].split("/"))
    names = _archive_dir_names(archive_dir, prof["progress_archive_prefix"])
    if names:
        main_dir = posixpath.dirname(prof["memory_progress"])
        bullets = []
        for name in names:
            target = posixpath.relpath(
                posixpath.join(prof["progress_archive_dir"], name), main_dir)
            bullets.append(messages.t("flow.archive.link", lang,
                                      name=name[:-3], target=target))
        _update_archive_section(plan["path"],
                                messages.t("flow.archive.section", lang),
                                bullets)
    return len(moved)


# ---------------------------------------------------------------------------
# 改动路径与检查
# ---------------------------------------------------------------------------

def git_output(root: str, *args):
    return doc_lint.git_output(root, *args)


def changed_paths(root: str, base_ref):
    """本轮改动（相对项目根、/ 分隔）：base..工作区 + 未跟踪文件。

    非 git 仓库或 base_ref 缺失时返回 None，调用方据此把依赖改动的检查降级。
    """
    if not base_ref:
        return None
    code, out, _err = git_output(root, "diff", "--name-only", base_ref)
    if code != 0:
        return None
    paths = [line.strip() for line in out.splitlines() if line.strip()]
    code, out, _err = git_output(root, "status", "--porcelain", "-z", "-uall")
    if code == 0:
        for record in out.split("\0"):
            if len(record) > 3:
                paths.append(record[3:])
    return sorted(set(doc_common.to_posix(path) for path in paths))


def _ignored(path: str, patterns) -> bool:
    return any(doc_common.fnmatch_path(path, pat) for pat in patterns)


def _rows(text: str):
    """markdown 表格的数据行（去掉表头与分隔线）。"""
    rows = []
    for line in (text or "").splitlines():
        line = line.strip()
        if not line.startswith("|"):
            continue
        cells = [cell.strip() for cell in line.strip("|").split("|")]
        if not cells or all(set(cell) <= set("-: ") for cell in cells):
            continue
        rows.append(cells)
    return rows[1:] if rows else rows          # 第一行是表头


def _has_date_since(text: str, start_date: str) -> bool:
    for row in _rows(text):
        for cell in row:
            for date in _DATE_RE.findall(cell)[:1]:
                if date >= start_date:
                    return True
    return False


def _mentions_task(text: str, task) -> bool:
    """正文是否指向该任务：任务 N、Task N 或 TASK-00N，或直接出现任务名称。"""
    if not task:
        return False
    number = task["number"]
    return bool(re.search(r"(?:任务|Task)\s*%d\b" % number, text or "")) \
        or bool(re.search(r"(?i)\bTASK[-\s]*0*%d\b" % number, text or "")) \
        or task["name"] in (text or "")


def _finding(findings, ident, level, ok, path, hint):
    findings.append({"id": ident, "level": level, "status": "pass" if ok else "fail",
                     "path": path, "hint": "" if ok else hint})


def check_project(root: str, config: dict, state: dict, task, closing=False):
    """按映射表检查产物，返回 findings 列表。

    level 为 error 的项影响退出码；warning 只提示（--strict 时升级）。
    closing=True 时额外检查「已执行」条目——它只在收尾那一刻才要求存在。
    """
    lang = language(config)
    prof = doc_common.profile(lang)
    flow = config.get("flow") if isinstance(config.get("flow"), dict) else {}
    findings = []
    task_text = read_text(task["path"]) if task else None
    tier = (task or {}).get("tier") or _DEFAULT_TIER
    is_registry = bool(task and task.get("kind") == "registry")

    # 1. 任务存在：旧任务文档查标题与索引登记；登记表任务没有任务文档，
    #    只查「正在执行」是否指向它（追溯链由后面的 trace-* 检查负责）。
    if task is None:
        findings.append({"id": "task-document", "level": "error", "status": "fail",
                         "path": "", "hint": messages.t("flow.hint.task_missing",
                                                        language(config))})
    else:
        if task.get("kind") != "registry":
            headings = [h.strip() for h in _H2_RE.findall(task_text or "")]
            # 模板标题可能带后缀（如「完成定义（DoD）」），用包含匹配避免把
            # 项目的正常写法判成缺标题。
            missing = [h for h in prof["task_headings"]
                       if not any(h in heading for heading in headings)]
            _finding(findings, "task-headings", "error", not missing, task["rel"],
                     messages.t("flow.hint.headings", language(config),
                                missing="、".join(missing)))

            # 2. 索引登记：索引文件里出现任务文档文件名即算登记
            index_path = os.path.join(docs_root(root, config),
                                      *prof["task_index"].split("/"))
            index_text = read_text(index_path) or ""
            _finding(findings, "task-index", "error", task["file"] in index_text,
                     prof["task_index"], messages.t("flow.hint.index", language(config)))

        # 3. 进度记忆「正在执行」指向本任务
        progress = read_text(progress_path(root, config)) or ""
        in_progress = section(progress, prof["progress_chapters"][0]) or ""
        _finding(findings, "progress-in-progress", "error",
                 _mentions_task(in_progress, task),
                 prof["memory_progress"],
                 messages.t("flow.hint.in_progress", language(config),
                            number=task["number"]))

        # 4. 追溯链：登记表里写了的需求 / 设计 / 用例 / 审核 / 计划路径
        #    必须真实存在。默认只提醒（trace_level=warning），配置成 error
        #    或 --strict 时才影响退出码；空单元格在解析阶段已经变成空串。
        if is_registry:
            links = task.get("links") or {}

            def _trace_file(key, rel):
                return os.path.join(docs_root(root, config), *rel.split("/"))

            def _required_trace(key, level):
                rel = links.get(key) or ""
                if not rel:
                    findings.append({
                        "id": "trace-" + key, "level": level, "status": "fail",
                        "path": "",
                        "hint": messages.t("flow.hint.tier_required", lang, tier=tier,
                                           kind=messages.t(_LINK_KIND_KEYS[key], lang))})
                    return
                _finding(findings, "trace-" + key, level,
                         os.path.isfile(_trace_file(key, rel)), rel,
                         messages.t("flow.hint.trace_" + key, lang))

            if tier == "full":
                trace_level = "error" if flow.get("trace_level") == "error" else "warning"
                for key in _LINK_KEYS:
                    rel = links.get(key) or ""
                    if not rel:
                        continue
                    _finding(findings, "trace-" + key, trace_level,
                             os.path.isfile(_trace_file(key, rel)), rel,
                             messages.t("flow.hint.trace_" + key, lang))
            elif tier == "native":
                for key in ("requirement", "design", "review"):
                    _required_trace(key, "error")
            elif tier == "tweak":
                rel = links.get("plan") or ""
                if not rel:
                    findings.append({
                        "id": "trace-plan", "level": "error", "status": "fail",
                        "path": "", "hint": messages.t("flow.hint.tweak_plan", lang)})
                else:
                    _finding(findings, "trace-plan", "error",
                             os.path.isfile(_trace_file("plan", rel)), rel,
                             messages.t("flow.hint.trace_plan", lang))
            elif tier == "hotfix":
                rel = links.get("plan") or ""
                if not rel:
                    findings.append({
                        "id": "hotfix-record", "level": "error", "status": "fail",
                        "path": "", "hint": messages.t("flow.hint.hotfix_record", lang)})
                else:
                    record_path = _trace_file("plan", rel)
                    record_text = read_text(record_path)
                    _finding(findings, "hotfix-record", "error",
                             record_text is not None, rel,
                             messages.t("flow.hint.hotfix_record", lang))
                    if record_text is not None:
                        headings = [m.group(1).strip()
                                    for m in re.finditer(r"(?m)^#{2,3}\s+(.+?)\s*$",
                                                         record_text)]
                        missing = [h for h in prof["bugfix_headings"]
                                   if not any(h in heading for heading in headings)]
                        _finding(findings, "hotfix-headings", "error", not missing, rel,
                                 messages.t("flow.hint.hotfix_headings", lang,
                                            missing=messages.t("flow.msg.number_sep",
                                                               lang).join(missing)))
                        index_path = os.path.join(
                            docs_root(root, config), *prof["bugfix_index"].split("/"))
                        index_text = read_text(index_path) or ""
                        _finding(findings, "hotfix-index", "error",
                                 posixpath.basename(rel) in index_text,
                                 prof["bugfix_index"],
                                 messages.t("flow.hint.hotfix_index", lang))

        if is_registry and not task.get("tier_valid", True):
            _finding(findings, "task-tier", "warning", False, task["rel"],
                     messages.t("flow.hint.bad_tier", lang,
                                value=task.get("tier_raw", "")))

        # 5. 登记表里同一编号出现多次：保留第一行，但必须提醒，避免静默选错任务。
        if task.get("duplicates"):
            _finding(findings, "duplicate-task", "warning", False, task["rel"],
                     messages.t("flow.hint.duplicate_task", lang,
                                numbers=messages.t("flow.msg.number_sep", lang).join(
                                    str(n) for n in task["duplicates"])))

    # 改动路径：非 git 时下面几项降级
    changed = changed_paths(root, state.get("base_ref") if state else None)
    docs_rel = doc_common.to_posix(prof["docs_root"])
    guard_ignore = (config.get("guard") or {}).get("ignore") or []
    start_date = (state or {}).get("start_date") or time.strftime("%Y-%m-%d")

    if changed is None:
        findings.append({"id": "changes", "level": "warning", "status": "fail",
                         "path": "", "hint": messages.t("flow.hint.no_git", language(config))})
        code_changed, test_changed = None, None
    else:
        code_changed = [p for p in changed
                        if not p.startswith(docs_rel + "/") and not p.startswith(".doc-kit/")
                        and not _ignored(p, guard_ignore)]
        test_patterns = flow.get("test_paths") or []
        test_changed = [p for p in code_changed
                        if any(doc_common.fnmatch_path(p, pat) for pat in test_patterns)]

    modules = flow.get("modules") if isinstance(flow.get("modules"), list) else []
    if code_changed is not None and not modules:
        findings.append({"id": "modules", "level": "warning", "status": "fail",
                         "path": "", "hint": messages.t("flow.hint.no_modules",
                                                        language(config))})
    matched_modules = []
    for module in modules:
        if not isinstance(module, dict):
            continue
        name = module.get("name") or module.get("design") or "module"
        patterns = module.get("paths") or []
        matched = [p for p in (code_changed or [])
                   if any(doc_common.fnmatch_path(p, pat) for pat in patterns)]
        if not matched:
            continue
        matched_modules.append((name, module.get("design", "")))
        if tier == "hotfix":
            continue
        design_rel = module.get("design") or ""
        design_path = os.path.join(docs_root(root, config), *design_rel.split("/"))
        design_text = read_text(design_path)
        _finding(findings, "module-design:" + name, "error", design_text is not None,
                 design_rel, messages.t("flow.hint.module_design", lang, name=name))
        if design_text is not None:
            log = section(design_text, prof["module_change_log_title"]) or ""
            _finding(findings, "module-log:" + name, "error",
                     _has_date_since(log, start_date) or _mentions_task(log, task),
                     design_rel, messages.t("flow.hint.module_log", lang,
                                            name=name, date=start_date))
        if tier == "full":
            test_design_text = read_text(os.path.join(
                docs_root(root, config), *prof["test_design"].split("/"))) or ""
            module_index = section(test_design_text, prof["test_design_module_title"]) or ""
            _finding(findings, "test-design:" + name, "warning", name in module_index,
                     prof["test_design"], messages.t("flow.hint.test_design",
                                                     lang, name=name))

    if code_changed is not None:
        unmapped = []
        for path in code_changed:
            if not any(isinstance(m, dict) and any(
                    doc_common.fnmatch_path(path, pat) for pat in (m.get("paths") or []))
                    for m in modules):
                unmapped.append(path)
        if unmapped:
            findings.append({"id": "unmapped", "level": "warning", "status": "fail",
                             "path": ", ".join(unmapped[:5]),
                             "hint": messages.t("flow.hint.unmapped", lang,
                                                count=len(unmapped))})
        if is_registry and tier != "full":
            escalate_limit = flow.get("escalate_files", 6)
            if (len(code_changed) > escalate_limit
                    or len(matched_modules) > 1):
                _finding(findings, "tier-hint", "warning", False, "",
                         messages.t("flow.hint.tier_escalate", lang, tier=tier,
                                    count=len(code_changed),
                                    modules=len(matched_modules),
                                    limit=escalate_limit))

    # 7/8. 改了测试文件：按档位检查测试记录
    if test_changed:
        if tier == "full":
            case_text = read_text(os.path.join(
                docs_root(root, config), *prof["test_case_log"].split("/"))) or ""
            _finding(findings, "case-log", "error",
                     _has_date_since(case_text, start_date),
                     prof["test_case_log"], messages.t("flow.hint.case_log",
                                                       lang, date=start_date))
            log_text = read_text(os.path.join(
                docs_root(root, config), *prof["test_log"].split("/"))) or ""
            _finding(findings, "test-log", "warning",
                     _has_date_since(log_text, start_date),
                     prof["test_log"], messages.t("flow.hint.test_log",
                                                  lang, date=start_date))
        elif tier == "native":
            case_text = read_text(os.path.join(
                docs_root(root, config), *prof["test_case_log"].split("/"))) or ""
            log_text = read_text(os.path.join(
                docs_root(root, config), *prof["test_log"].split("/"))) or ""
            ok = (_has_date_since(case_text, start_date)
                  or _has_date_since(log_text, start_date))
            findings.append({
                "id": "test-record", "level": "error",
                "status": "pass" if ok else "fail",
                "path": prof["test_case_log"] + " / " + prof["test_log"],
                "hint": "" if ok else messages.t("flow.hint.test_record", lang,
                                                 date=start_date)})

    # 9. 测试报告：只要求 full 档位
    if tier == "full":
        report_level = "error" if flow.get("require_report") else "warning"
        report_text = read_text(os.path.join(
            docs_root(root, config), *prof["test_report"].split("/"))) or ""
        report_section = section(report_text, prof["test_report_section"]) or ""
        _finding(findings, "test-report", report_level,
                 bool(task) and _mentions_task(report_section, task),
                 prof["test_report"], messages.t("flow.hint.report", lang))

    if flow.get("strict"):
        for item in findings:
            if item["level"] == "warning":
                item["level"] = "error"
    return findings


# ---------------------------------------------------------------------------
# 三个子命令
# ---------------------------------------------------------------------------

def _link_parts(task, language_code: str) -> list:
    """把任务关联路径渲染成「需求 `路径`」这样的片段列表，按固定顺序。"""
    links = (task or {}).get("links") or {}
    parts = []
    for key in _LINK_KEYS:
        path = links.get(key) or ""
        if path:
            parts.append(messages.t(
                "flow.progress.link_item", language_code,
                kind=messages.t(_LINK_KIND_KEYS[key], language_code), path=path))
    return parts


def _in_progress_body(task: dict, language_code: str) -> str:
    """生成「正在执行」正文：当前任务、关联路径、关注文件、待决策。"""
    if task.get("kind") == "registry":
        line = messages.t("flow.progress.line_registry", language_code,
                          number=task["number"], name=task["name"], path=task["rel"])
    else:
        line = messages.t("flow.progress.line", language_code,
                          number=task["number"], name=task["name"], path=task["rel"])
    parts = _link_parts(task, language_code)
    if task.get("kind") == "registry":
        if parts:
            links_line = messages.t("flow.progress.links", language_code,
                                    links=messages.t("flow.progress.link_sep",
                                                     language_code).join(parts))
        else:
            links_line = messages.t("flow.progress.no_links", language_code)
    else:
        # 旧任务本来就没有登记表，写「关联：（登记表未填）」会误导读者。
        links_line = None
    files = messages.t("flow.progress.files", language_code)
    decisions = messages.t("flow.progress.decisions", language_code)
    lines = [line]
    if links_line is not None:
        lines.append(links_line)
    lines.extend([files, decisions])
    return "\n".join(lines)


def cmd_start(args) -> int:
    root = project_root(args.target)
    try:
        config = load_config(root)
    except doc_common.ConfigError as exc:
        print(messages.t("flow.err.config", doc_common.DEFAULT_LANGUAGE, error=exc),
              file=sys.stderr)
        return 2
    lang = language(config)
    task = discover_task(root, config, args.task)
    if task is None:
        print(messages.t("flow.err.no_task", lang, number=args.task), file=sys.stderr)
        return 2
    if task.get("duplicates"):
        print(messages.t("flow.msg.duplicate_tasks", lang,
                         numbers=messages.t("flow.msg.number_sep", lang).join(
                             str(n) for n in task["duplicates"])),
              file=sys.stderr)
    text = read_text(task["path"]) or ""
    # 登记表任务的标题直接来自表格；旧任务文档才从 H1 取。
    title = task["name"] if task.get("kind") == "registry" else task_title(task, text)
    code, out, _err = git_output(root, "rev-parse", "HEAD")
    base_ref = out.strip() if code == 0 and out.strip() else None
    state = {
        "version": STATE_VERSION,
        "task": task["number"],
        "task_doc": task["rel"],
        "name": task["name"],
        "title": title,
        "started_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "start_date": time.strftime("%Y-%m-%d"),
        "base_ref": base_ref,
        "language": lang,
    }
    save_state(root, state)
    if not replace_progress_section(root, config,
                                    doc_common.profile(lang)["progress_chapters"][0],
                                    _in_progress_body({"number": task["number"],
                                                       "name": title,
                                                       "rel": task["rel"],
                                                       "kind": task.get("kind", "legacy"),
                                                       "links": task.get("links") or {}}, lang)):
        print(messages.t("flow.err.no_progress", lang,
                         path=doc_common.profile(lang)["memory_progress"]),
              file=sys.stderr)
        return 2
    print(messages.t("flow.msg.started", lang, number=task["number"], name=title,
                     path=task["rel"]))
    if base_ref is None:
        print(messages.t("flow.msg.no_base", lang), file=sys.stderr)
    return 0


def _print_findings(findings, lang, json_mode=False) -> int:
    errors = [f for f in findings if f["level"] == "error" and f["status"] == "fail"]
    if json_mode:
        print(json.dumps(findings, ensure_ascii=False))
    else:
        for item in findings:
            if item["status"] == "pass":
                continue
            print(messages.t("flow.msg.finding", lang,
                             level=item["level"], artifact=item["id"],
                             path=item["path"], hint=item["hint"]))
        if errors:
            print(messages.t("flow.msg.failed", lang, count=len(errors)))
        else:
            print(messages.t("flow.msg.passed", lang))
    return 1 if errors else 0


def _state_for_check(root, config, args):
    """取检查用的状态与任务：优先读 start 记录，没有就按 --task/最大编号退化。

    退化状态没有 git 基线、起始日期按今天算；只做不依赖改动的检查。
    返回 (state, task)；找不到任务时返回 (None, None)。
    """
    state = load_state(root)
    if state is not None:
        return state, discover_task(root, config, state.get("task"))
    task = discover_task(root, config, args.task)
    if task is None:
        return None, None
    return {"task": task["number"], "task_doc": task["rel"], "name": task["name"],
            "start_date": time.strftime("%Y-%m-%d"), "base_ref": None,
            "language": language(config)}, task


def cmd_check(args) -> int:
    root = project_root(args.target)
    try:
        config = load_config(root)
    except doc_common.ConfigError as exc:
        print(messages.t("flow.err.config", doc_common.DEFAULT_LANGUAGE, error=exc),
              file=sys.stderr)
        return 2
    lang = language(config)
    state, task = _state_for_check(root, config, args)
    if state is None:
        print(messages.t("flow.err.state_missing", lang), file=sys.stderr)
        return 2
    findings = check_project(root, config, state, task)
    if args.strict:
        for item in findings:
            if item["level"] == "warning":
                item["level"] = "error"
    return _print_findings(findings, lang, args.json)


def cmd_close(args) -> int:
    root = project_root(args.target)
    try:
        config = load_config(root)
    except doc_common.ConfigError as exc:
        print(messages.t("flow.err.config", doc_common.DEFAULT_LANGUAGE, error=exc),
              file=sys.stderr)
        return 2
    lang = language(config)
    state = load_state(root)
    if state is None:
        print(messages.t("flow.err.state_missing", lang), file=sys.stderr)
        return 2
    task = discover_task(root, config, state.get("task"))
    findings = check_project(root, config, state, task)
    code = _print_findings(findings, lang, args.json)
    if code != 0:
        return code
    title = state.get("title") or (task["name"] if task else "")
    task_number = state.get("task")
    date = time.strftime("%Y-%m-%d")
    number = next_progress_number(root, config)
    registry = bool(task and task.get("kind") == "registry")
    if lang == "en":
        full_title = ("TASK-%03d: %s" % (task_number, title)) if registry \
            else ("Task %d: %s" % (task_number, title))
        entry = "- %d (%s) **%s**\n  **Conclusion**: (to be filled)\n  **Verification**: (to be filled)\n" % (
            number, date, full_title)
    else:
        full_title = ("TASK-%03d：%s" % (task_number, title)) if registry \
            else ("任务 %d：%s" % (task_number, title))
        entry = "- %d（%s）**%s**\n  **结论**：（待补充）\n  **验证**：（待补充）\n" % (
            number, date, full_title)
    parts = _link_parts(task or {}, lang)
    if parts:
        entry += messages.t("flow.progress.entry_links", lang,
                            links=messages.t("flow.progress.link_sep", lang).join(parts))
    if not insert_progress_entry(root, config, entry):
        print(messages.t("flow.err.no_progress", lang,
                         path=doc_common.profile(lang)["memory_progress"]),
              file=sys.stderr)
        return 2
    # 收尾时自动应用归档阈值：不再要求用户或 AI 额外敲归档命令；没有满足
    # 条件的条目时静默，正常小项目输出保持原样。
    archived_tasks = archive_tasks(root, config, apply=True)
    archived_entries = archive_progress(root, config, apply=True)
    clear_state(root)
    print(messages.t("flow.msg.closed", lang, number=task_number, date=date))
    if archived_tasks or archived_entries:
        print(messages.t("flow.archive.done", lang,
                         tasks=archived_tasks, entries=archived_entries))
    return 0


def cmd_archive(args) -> int:
    """按阈值归档任务索引与进度记忆；默认 dry-run，--apply 才写文件。

    检测由 doc_lint I03 与 `flow close` 承担；AI 看到 I03 提醒后直接运行
    `flow archive --apply`，不需要用户手敲归档命令。
    """
    root = project_root(args.target)
    try:
        config = load_config(root)
    except doc_common.ConfigError as exc:
        print(messages.t("flow.err.config", doc_common.DEFAULT_LANGUAGE, error=exc),
              file=sys.stderr)
        return 2
    lang = language(config)
    task_plan = task_archive_plan(root, config)
    progress_plan = progress_archive_plan(root, config)
    task_count, entry_count = task_plan["count"], progress_plan["count"]
    if not task_count and not entry_count:
        print(messages.t("flow.archive.none", lang))
        return 0
    if not args.apply:
        print(messages.t("flow.archive.dry", lang,
                         tasks=task_count, entries=entry_count))
        return 0
    tasks_done = archive_tasks(root, config, apply=True)
    entries_done = archive_progress(root, config, apply=True)
    print(messages.t("flow.archive.done", lang,
                     tasks=tasks_done, entries=entries_done))
    return 0


def cmd_context(args) -> int:
    """按代码路径输出「改这个模块前该读哪些文档」。

    先按 `flow.modules[].paths` 匹配模块；再取当前任务的追溯链接。匹配到
    模块时用模块的详细设计覆盖任务里的设计路径。没有模块命中时只提示，
    仍返回 0；`--json` 时输出固定结构的 JSON。
    """
    root = project_root(args.target)
    try:
        config = load_config(root)
    except doc_common.ConfigError as exc:
        print(messages.t("flow.err.config", doc_common.DEFAULT_LANGUAGE, error=exc),
              file=sys.stderr)
        return 2
    lang = language(config)
    flow = config.get("flow") if isinstance(config.get("flow"), dict) else {}
    modules = flow.get("modules") if isinstance(flow.get("modules"), list) else []
    # 路径统一成相对项目根的 POSIX 形式，映射表与 git 输出使用同一口径。
    # 相对路径按项目根解释，不按当前工作目录解释，避免测试 / 钩子在不同
    # 目录下调用时给出不同的匹配结果。
    given = args.path
    if not os.path.isabs(given):
        given = os.path.join(root, given)
    rel = doc_common.to_posix(os.path.relpath(os.path.abspath(given), root))
    matched = None
    for module in modules:
        if not isinstance(module, dict):
            continue
        if any(doc_common.fnmatch_path(rel, pattern)
               for pattern in (module.get("paths") or [])):
            matched = module
            break
    state, task = _state_for_check(root, config, args)
    # `context --task N` 显式指定任务时优先于状态文件；找不到就报错，
    # 不能悄悄沿用状态里的旧任务，避免输出错误任务的文档链接。
    if getattr(args, "task", None) is not None:
        chosen = discover_task(root, config, args.task)
        if chosen is None:
            print(messages.t("flow.err.no_task", lang, number=args.task), file=sys.stderr)
            return 2
        task = chosen
    links = dict(task.get("links") or {}) if task else {}
    if matched and matched.get("design"):
        links["design"] = matched.get("design")

    if getattr(args, "json", False):
        data = {
            "path": rel,
            "module": (matched or {}).get("name") or "",
            "task": ({"number": task["number"], "title": task["name"]}
                     if task else None),
            "links": links,
        }
        print(json.dumps(data, ensure_ascii=False))
        return 0

    if matched is None:
        print(messages.t("flow.msg.context_no_module", lang, path=rel))
        return 0
    # 固定顺序：任务、模块、需求、设计、用例、审核、计划。
    if task:
        print(messages.t("flow.msg.context", lang,
                         number=task["number"], title=task["name"]))
    else:
        print(messages.t("flow.msg.context_no_task", lang))
    print(messages.t("flow.msg.context_module", lang,
                     name=matched.get("name") or matched.get("design") or "module"))
    for key in _LINK_KEYS:
        path = links.get(key) or ""
        if path:
            print(messages.t("flow.msg.context_link", lang,
                             kind=messages.t(_LINK_KIND_KEYS[key], lang), path=path))
    return 0


def _legacy_task_numbers(root: str, config: dict) -> list:
    """旧任务目录里已有的编号；`task next-id` 要避免与它们撞号。"""
    return [number for number, _title, _rel in _legacy_task_docs(root, config)]


def _legacy_task_docs(root: str, config: dict) -> list:
    """列出旧任务文档：[(编号, 标题, 相对文档根路径), ...]。

    标题优先取 H1（去掉「任务 N：」前缀），取不到用文件名里的名称。
    """
    prof = doc_common.profile(language(config))
    directory = os.path.join(docs_root(root, config), *prof["task_dir"].split("/"))
    suffix = prof["task_suffix"]
    docs = []
    try:
        names = os.listdir(directory)
    except OSError:
        return docs
    for name in sorted(names):
        if not name.endswith(suffix):
            continue
        head = name[: -len(suffix)]
        if "." not in head:
            continue
        prefix, title = head.split(".", 1)
        if not prefix.isdigit():
            continue
        path = os.path.join(directory, name)
        text = read_text(path) or ""
        match = _H1_RE.search(text)
        if match:
            cleaned = re.sub(r"^(?:任务|Task)\s*\d+\s*[：:]\s*", "", match.group(1).strip())
            title = cleaned or title
        docs.append((int(prefix), title, prof["task_dir"] + "/" + name))
    return docs


def _table_blocks(text: str):
    """列出文档里的所有 Markdown 表格：[(表头, 数据行), ...]。"""
    lines = doc_lint.strip_code(text or "").splitlines()
    blocks = []
    index = 0
    while index + 1 < len(lines):
        header = lines[index].strip()
        if header.startswith("|") and _separator_row(lines[index + 1]):
            headers = _cells(header)
            rows = []
            index += 2
            while index < len(lines) and lines[index].strip().startswith("|"):
                if not _separator_row(lines[index]):
                    rows.append(_cells(lines[index]))
                index += 1
            blocks.append((headers, rows))
            continue
        index += 1
    return blocks


def _old_nav_rows(text: str):
    """找旧索引的「序号 / 任务 / 状态 / 文档」表；找不到返回 (None, [])。"""
    for headers, rows in _table_blocks(text):
        if "序号" in headers and "任务" in headers:
            return headers, rows
    return None, []


def _migrate_task_index(root: str, config: dict, language_code: str, apply: bool) -> int:
    """把旧的「按实施顺序」索引一次性迁移成新 9 列导航表。

    旧索引原文保存到剖面的 `task_history_index`；旧任务文档保持不动。
    默认 dry-run，只有 `--apply` 才写文件。
    """
    prof = doc_common.profile(language_code)
    base = docs_root(root, config)
    index_path = os.path.join(base, *prof["task_index"].split("/"))
    history_rel = prof["task_history_index"]
    history_path = os.path.join(base, *history_rel.split("/"))
    old_text = read_text(index_path)
    if old_text is None:
        print(messages.t("flow.task.migrate_no_old", language_code), file=sys.stderr)
        return 2
    reg = prof["task_registry_headers"]
    link_headers = tuple(reg[key]
                         for key in ("requirement", "design", "test_case", "review", "plan"))
    if _registry_rows(old_text, reg["number"], reg["title"], link_headers):
        unregistered = _unregistered_legacy_docs(root, config)
        if unregistered:
            print(messages.t("flow.task.legacy_manual", language_code,
                             count=len(unregistered)))
        else:
            print(messages.t("flow.task.migrate_current", language_code))
        return 0
    headers, rows = _old_nav_rows(old_text)
    legacy = _legacy_task_docs(root, config)
    if headers is None and not legacy:
        print(messages.t("flow.task.migrate_no_old", language_code), file=sys.stderr)
        return 2
    if os.path.exists(history_path):
        print(messages.t("flow.task.migrate_conflict", language_code,
                         path=history_rel), file=sys.stderr)
        return 2
    migrated = []
    if headers is not None:
        num_i = headers.index("序号")
        title_i = headers.index("任务")
        status_i = headers.index("状态") if "状态" in headers else None
        doc_i = headers.index("文档") if "文档" in headers else None
        for row in rows:
            number = _task_number(row[num_i]) if num_i < len(row) else None
            title = row[title_i].strip() if title_i < len(row) else ""
            if number is None or not title:
                continue
            status = row[status_i].strip() if status_i is not None and status_i < len(row) else "—"
            doc = row[doc_i].strip() if doc_i is not None and doc_i < len(row) else "—"
            migrated.append((number, title, status or "—", doc or "—"))
    # 旧索引没有列到的旧任务文档也一并登记，保证迁移后仍可查询。
    seen = {number for number, _title, _status, _doc in migrated}
    index_dir = posixpath.dirname(prof["task_index"])
    for number, title, rel in legacy:
        if number in seen:
            continue
        link = posixpath.relpath(rel, index_dir)
        migrated.append((number, title, "—",
                         "[%s](%s)" % (posixpath.basename(rel), link)))
    if not migrated:
        print(messages.t("flow.task.migrate_no_old", language_code), file=sys.stderr)
        return 2
    table_header, table_sep = _task_table_lines(prof)
    lines = [messages.t("flow.task.migrate_heading", language_code), "",
             messages.t("flow.task.migrate_updated", language_code,
                        date=time.strftime("%Y-%m-%d")), "",
             messages.t("flow.task.migrate_nav", language_code), "",
             table_header, table_sep]
    for number, title, status, doc in sorted(migrated):
        lines.append("| TASK-%03d | %s | — | — | — | — | — | %s | full | %s |"
                     % (number, title, status, doc))
    lines.extend(["", messages.t("flow.task.migrate_note", language_code,
                                 history=history_rel, task_dir=prof["task_dir"])])
    new_text = "\n".join(lines) + "\n"
    if not apply:
        print(messages.t("flow.task.migrate_dry", language_code,
                         count=len(migrated), history=history_rel))
        return 0
    write_text_atomic(history_path, old_text)
    write_text_atomic(index_path, new_text)
    print(messages.t("flow.task.migrate_done", language_code,
                     count=len(migrated), history=history_rel))
    return 0


def _unregistered_legacy_docs(root: str, config: dict) -> list:
    """旧任务文档里尚未出现在新索引 / 归档中的条目。"""
    registered = {task["number"] for task in _all_registry_tasks(root, config)}
    return [doc for doc in _legacy_task_docs(root, config)
            if doc[0] not in registered]


def cmd_task(args) -> int:
    """任务索引的只读查询：next-id / show / list / search。

    只读主索引与归档分片，不修改任何文件；输出固定、每行一条，便于模型
    用 `rg` 或脚本消费，避免把整份索引读进上下文。
    """
    root = project_root(args.target)
    try:
        config = load_config(root)
    except doc_common.ConfigError as exc:
        print(messages.t("flow.err.config", doc_common.DEFAULT_LANGUAGE, error=exc),
              file=sys.stderr)
        return 2
    lang = language(config)

    if args.task_command == "migrate-index":
        return _migrate_task_index(root, config, lang, args.apply)

    if args.task_command == "next-id":
        numbers = [task["number"] for task in _all_registry_tasks(root, config)]
        numbers.extend(_legacy_task_numbers(root, config))
        print(max(numbers) + 1 if numbers else 1)
        return 0

    if args.task_command == "show":
        number = _task_number(args.task_id)
        task = discover_task(root, config, number) if number is not None else None
        if task is None or task.get("kind") != "registry":
            print(messages.t("flow.err.no_task", lang, number=args.task_id),
                  file=sys.stderr)
            return 2
        print(messages.t("flow.task.show_header", lang,
                         identifier=task["file"], title=task["name"]))
        for key in _LINK_KEYS:
            value = task["links"].get(key) or ""
            if value:
                print(messages.t("flow.task.field", lang,
                                 label=messages.t(_LINK_KIND_KEYS[key], lang),
                                 value=value))
        if task.get("module"):
            print(messages.t("flow.task.field", lang,
                             label=messages.t("flow.task.module", lang),
                             value=task["module"]))
        if task.get("status"):
            print(messages.t("flow.task.field", lang,
                             label=messages.t("flow.task.status", lang),
                             value=task["status"]))
        print(messages.t("flow.task.field", lang,
                         label=messages.t("flow.task.tier", lang),
                         value=task.get("tier") or _DEFAULT_TIER))
        return 0

    tasks = _all_registry_tasks(root, config)
    legacy = _unregistered_legacy_docs(root, config)
    if legacy:
        print(messages.t("flow.task.legacy_hint", lang, count=len(legacy)),
              file=sys.stderr)
    if args.task_command == "list":
        status = (args.status or "").strip().lower()
        module = (args.module or "").strip().lower()
        matched = [task for task in tasks
                   if (not status or task["status"].lower() == status)
                   and (not module or module in task["module"].lower())]
        if args.limit is not None:
            matched = matched[:args.limit]
    else:
        keyword = (args.keyword or "").strip().lower()
        matched = [task for task in tasks
                   if keyword and (keyword in task["name"].lower()
                                   or any(keyword in (value or "").lower()
                                          for value in task["links"].values()))]
    for task in matched:
        print(messages.t("flow.task.list_item", lang,
                         identifier=task["file"], title=task["name"],
                         status=task["status"] or "—",
                         tier=task.get("tier") or _DEFAULT_TIER))
    if not matched:
        print(messages.t("flow.task.no_match", lang))
    return 0


def _ordered_progress_shards(root: str, config: dict):
    """进度记忆查询顺序：主文件在前，归档分片按年份从新到旧。"""
    shards = _progress_archive_shards(root, config)
    return [shards[0]] + list(reversed(shards[1:]))


def cmd_progress(args) -> int:
    """只读查询进度记忆：list 输出摘要与最近条目，show 输出单条全文。"""
    root = project_root(args.target)
    try:
        config = load_config(root)
    except doc_common.ConfigError as exc:
        print(messages.t("flow.err.config", doc_common.DEFAULT_LANGUAGE, error=exc),
              file=sys.stderr)
        return 2
    lang = language(config)
    prof = doc_common.profile(lang)
    if args.progress_command == "list":
        path = progress_path(root, config)
        text = read_text(path)
        if text is None:
            print(messages.t("flow.err.no_progress", lang,
                             path=prof["memory_progress"]), file=sys.stderr)
            return 2
        lines = []
        for chapter in prof["progress_chapters"][:2]:
            body = (section(text, chapter) or "").strip()
            lines.extend(["## " + chapter, body or messages.t("flow.progress.none", lang), ""])
        lines.append("## " + prof["progress_chapters"][2])
        limit = args.limit if args.limit is not None else 10
        shown = 0
        for _rel, shard_path in _ordered_progress_shards(root, config):
            shard_text = read_text(shard_path) or ""
            shard_lines = shard_text.splitlines()
            for _number, _old, start, _end in doc_lint.progress_entries(
                    shard_text, prof, lang):
                if start < 1 or start > len(shard_lines):
                    continue
                if shown >= limit:
                    break
                lines.append(shard_lines[start - 1].strip())
                shown += 1
            if shown >= limit:
                break
        if shown == 0:
            lines.append(messages.t("flow.progress.none", lang))
        print("\n".join(lines))
        return 0
    if args.progress_command == "show":
        number = args.entry
        for _rel, shard_path in _ordered_progress_shards(root, config):
            shard_text = read_text(shard_path) or ""
            shard_lines = shard_text.splitlines()
            for entry_number, _old, start, end in doc_lint.progress_entries(
                    shard_text, prof, lang):
                if entry_number != number:
                    continue
                print("\n".join(shard_lines[start - 1:end]).rstrip())
                return 0
        print(messages.t("flow.err.no_progress_entry", lang, number=number),
              file=sys.stderr)
        return 2
    return 2


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="doc-kit flow",
                                     description="任务开始 / 检查 / 收尾")
    sub = parser.add_subparsers(dest="command", required=True)

    start = sub.add_parser("start", help="记录当前任务并重写「正在执行」")
    start.add_argument("--task", type=int, default=None, help="任务编号；默认取最大编号")
    start.add_argument("--target", default=".", help="项目根，默认当前目录")

    check = sub.add_parser("check", help="按映射表检查产物")
    check.add_argument("--task", type=int, default=None)
    check.add_argument("--target", default=".")
    check.add_argument("--json", action="store_true")
    check.add_argument("--strict", action="store_true",
                       help="把提醒升级为错误（也可在 config.flow.strict 打开）")

    close = sub.add_parser("close", help="检查通过后写「已执行」并清除状态")
    close.add_argument("--task", type=int, default=None)
    close.add_argument("--target", default=".")
    close.add_argument("--json", action="store_true")

    context = sub.add_parser("context", help="按代码路径查关联文档")
    context.add_argument("path", help="代码路径（相对项目根或绝对路径）")
    context.add_argument("--task", type=int, default=None)
    context.add_argument("--target", default=".")
    context.add_argument("--json", action="store_true")

    task = sub.add_parser("task", help="任务索引查询")
    task_sub = task.add_subparsers(dest="task_command", required=True)

    next_id = task_sub.add_parser("next-id", help="输出下一个 TASK 编号")
    next_id.add_argument("--target", default=".")

    show = task_sub.add_parser("show", help="显示单个任务")
    show.add_argument("task_id", help="TASK-001 或 1")
    show.add_argument("--target", default=".")

    list_cmd = task_sub.add_parser("list", help="列出任务")
    list_cmd.add_argument("--status", default=None)
    list_cmd.add_argument("--module", default=None)
    list_cmd.add_argument("--limit", type=int, default=None)
    list_cmd.add_argument("--target", default=".")

    search = task_sub.add_parser("search", help="按关键词搜索任务")
    search.add_argument("keyword")
    search.add_argument("--target", default=".")

    migrate = task_sub.add_parser("migrate-index", help="把旧任务索引迁移成新格式")
    migrate.add_argument("--apply", action="store_true",
                         help="真正写文件；默认只打印计划")
    migrate.add_argument("--target", default=".")

    archive = sub.add_parser("archive", help="按阈值归档任务索引与进度记忆")
    archive.add_argument("--apply", action="store_true",
                         help="真正写文件；默认只打印计划")
    archive.add_argument("--target", default=".")

    progress = sub.add_parser("progress", help="查询进度记忆")
    progress_sub = progress.add_subparsers(dest="progress_command", required=True)
    plist = progress_sub.add_parser("list", help="列出进度记忆摘要")
    plist.add_argument("--limit", type=int, default=None)
    plist.add_argument("--target", default=".")
    pshow = progress_sub.add_parser("show", help="显示单条进度条目")
    pshow.add_argument("entry", type=int, help="进度条目编号")
    pshow.add_argument("--target", default=".")
    return parser


def main(argv=None) -> int:
    doc_common.reconfigure_stdio()
    args = build_parser().parse_args(argv)
    if args.command == "start":
        return cmd_start(args)
    if args.command == "close":
        return cmd_close(args)
    if args.command == "context":
        return cmd_context(args)
    if args.command == "task":
        return cmd_task(args)
    if args.command == "archive":
        return cmd_archive(args)
    if args.command == "progress":
        return cmd_progress(args)
    return cmd_check(args)


if __name__ == "__main__":
    sys.exit(main())
