"""doc-kit 文档自检（lint）：规则注册表、全量 / 单文件两种模式、级别、基线、命令行。

职责：
- `RULE_TABLE` / `RULES` 登记全部检查规则。每条规则是一个函数，产出
  `(行号, 说明, 默认级别)`（文件级）或 `(路径, 行号, 说明, 默认级别)`（项目级）。
- `lint_project` 做全量检查：先跑项目级规则，再对文档根下每份未排除的 .md
  跑文件级规则。
- `lint_files` 做单文件检查：只跑文件级规则，跳过非 .md、不存在的、
  被排除的，以及既不在文档根下也不是项目根 AGENTS.md / CLAUDE.md 的文件。
- 级别：配置里配了 off 的规则不跑；配了 error / warning 的规则，其全部发现
  都用配置的级别；没配则用发现自带的默认级别。`READ` 伪规则（文件无法解码）
  恒为 warning，不能配置、不能关闭，也不受 `only` 影响。
- 基线：`tools/doc_kit/lint_baseline.json` 里记录的发现计入 suppressed，
  不放进 findings；`ignore_baseline=True` 或命令行 `--ignore-baseline` 时全部照报。

用法：

    python3 tools/doc_kit/doc_lint.py [--root DIR] [--config FILE] [--json]
                                      [--only X01,Y01] [--strict] [--quiet-warnings]
                                      [--ignore-baseline] [--write-baseline]
                                      [--file PATH ...] [--staged]
    python3 tools/doc_kit/doc_lint.py init-config [--root DIR] [--config FILE]

`--file` 只检查给出的文件（可重复，每次可给多个），`--staged` 只检查 git
已暂存的文档，两者互斥；子命令 `init-config` 把默认配置写到
`<项目根>/tools/doc_kit/config.json`（或 `--config` 指定的路径），文件已存在
时不覆盖。

退出码（与设计 5.6 一致）：
- 0：没有 error（warning 不算失败）；
- 1：有 error；或没有 error，但给了 `--strict` 且有 warning；
- 2：用法或配置错误（配置文件坏了、规则号不认识、参数拼错等）。

本脚本只读；显式的写文件入口只有 `--write-baseline` 与 `init-config`。
`--write-baseline` 只写基线并打印路径，不按本次发现的级别决定退出码——写成功
时恒退出 0；写失败（目录不可写等）退出 2。`init-config` 的退出码见子命令说明。
"""
from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import urllib.parse
from collections import namedtuple

# 以脚本方式运行时禁止写 .pyc：安装到目标项目后，任何运行方式都不应新增文件
# （全局约束只允许显式的 --write-baseline / init-config / --json-out 写文件）。
# 必须在 `import doc_common` 之前设置，否则 doc_common 的字节码缓存已经落盘；
# `__main__` 守卫避免影响测试进程导入本模块。将来的 doc_hooks.py 也要照做。
if __name__ == "__main__":
    sys.dont_write_bytecode = True

import doc_common
import messages

# 一条检查规则：
#   id            —— 规则号（如 "S01"），配置与基线都用它标识规则；
#   name          —— 规则的中文名称；
#   default_level —— 发现自带的默认级别（"error" / "warning"），配置可覆盖；
#   scope         —— "file"：run(ctx, path) 逐文件产出三元组；
#                    "project"：run(ctx) 只在全量模式产出四元组；
#   run           —— 规则函数。
Rule = namedtuple("Rule", "id name default_level scope run")

# 文档里的一个行内链接或图片链接：
#   line   —— 链接所在行号（从 1 起）；
#   target —— 括号里的原文，已去掉尖括号与可选的 "标题"（如 "b.md"、"e f.md#x"）；
#             保留百分号编码等原文，由调用方决定是否解码。
#   raw    —— 括号里的原文（未去掉尖括号与标题）；L01 用它识别「含空格却没加
#             尖括号」的目标，从而给出对应的提示而不是检查截断后的路径。
Link = namedtuple("Link", "line target raw")

# 一条发现的形状：{"rule": str, "level": str, "file": str, "line": int | None,
# "message": str}。file 是相对项目根的 POSIX 路径；line 为 None 表示整份文档
# 或无法定位到行。
Finding = dict

# 伪规则号：文件无法按 UTF-8 解码时登记的一条 warning。它不是真正的规则，
# 因此不进入 RULES，也不能在配置里设置级别。
READ_RULE_ID = "READ"

# `READ` 发现的说明文本。
READ_MESSAGE = "lint.read.message"  # 消息键；实际文案从 messages.py 按语言取

# 配置里可以覆盖发现级别的两个值（"off" 表示不跑该规则）。
_ACTIVE_LEVELS = ("error", "warning")


class GitCommandError(Exception):
    """git 命令无法执行时抛出：git 不在 PATH，或命令本身失败。

    与「项目不在 git 仓库里」区分开：后者由 `staged_docs` 返回 None 表示，
    调用方据此报「不在 git 仓库」；本异常表示命令跑不起来（如退出码 127），
    调用方应报「无法获取 git 暂存列表」而不是误报项目不在仓库里。
    """

# 围栏代码块的开启行：最多 3 个前导空格，后接连续三个及以上的反引号或波浪号。
# 缩进 4 格及以上的反引号行属于缩进代码块，不按围栏处理。
_FENCE_RE = re.compile(r"^( {0,3})(`{3,}|~{3,})")

# 行内代码：一对等长的反引号串夹住的内容；允许跨行，但空行是段落边界，不能跨过。
_INLINE_CODE_RE = re.compile(r"(`+)(?:(?!\n[ \t]*\n).)*?\1", re.DOTALL)

# 代码块之外的标题行：1~6 个 #、空白、标题文字、行尾可选的 #。
_HEADING_RE = re.compile(r"^(#{1,6})\s+(.*?)\s*#*\s*$")

# 行内链接与图片链接：可选的 !，方括号文字（不含 ] 与换行），括号目标。
# 目标里允许一层平衡圆括号（如 `foo_(bar).md`），也允许尖括号与可选的 "标题"，
# 后两样在 _clean_link_target 里去掉。目标不跨行。
_LINK_RE = re.compile(r"!?\[[^\]\n]*\]\(((?:[^()\n]|\([^()\n]*\))*)\)")

# 视为外部链接、L01/L02 都不检查的 URL 前缀（比较时先转小写）。
_EXTERNAL_PREFIXES = ("http://", "https://", "mailto:")

# 以下是中文剖面的兼容别名：保留给外部调用者与老测试按名字引用，值必须与
# doc_common.profile("zh") 的对应项一致。规则函数不得直接引用它们——规则一律
# 通过 LintContext.profile 取值，否则英文项目会退回中文路径与章节名。

# 中文剖面的取值在这里派生一次：这些常量保留给外部调用者与老测试，但不再
# 写中文路径 / 章节 / 正则的字面量。规则函数本身一律通过 `LintContext.profile`
# 取值；只有默认参数与兼容别名用这份中文剖面。
_ZH_PROFILE = doc_common.profile("zh")

# 骨架文档里缺了就算 error 的三份：文档入口与两份记忆文件；其余骨架文档缺失只报 warning。
_REQUIRED_SKELETON = _ZH_PROFILE["required_skeleton"]

# 两份记忆文档相对文档根的路径（S02 / S03 与 M01~M04 共用同一份取值）。
MEMORY_DOC = _ZH_PROFILE["memory_experience"]
PROGRESS_DOC = _ZH_PROFILE["memory_progress"]

# 经验记忆必须有的四个二级标题前缀；章节名后面带括号说明也算命中。
REQUIRED_MEMORY_CHAPTERS = _ZH_PROFILE["experience_chapters"]

# 经验条目的行首：`- YYYY-MM-DD：`（日期后用全角冒号）。
ENTRY_RE = _ZH_PROFILE["memory_entry_re"]

# 进度记忆的三个二级标题，必须按这个顺序出现。
_PROGRESS_CHAPTERS = _ZH_PROFILE["progress_chapters"]

# 进度条目行首的三种写法，顺序即匹配优先级（全角括号、半角括号、旧冒号）。
PROGRESS_ENTRY_RES = _ZH_PROFILE["progress_entry_res"]

# I01 的说明文本：全量模式逐文件报告与单文件模式的未链接提醒共用。
_I01_MESSAGE = "lint.i01.unreachable"  # 消息键；实际文案从 messages.py 按语言取

# D01 检查的文档范围：相对文档根的通配模式，语义见 doc_common.fnmatch_path。
# 概要设计、详细设计、规范、代码检查、任务文档、问题文档是「有成文头部」的类型；
# index.md 与记忆文件不在此列。模板文件由 doc_common.is_excluded 另行排除。
D01_GLOBS = _ZH_PROFILE["d01_globs"]

# D01 要求的日期格式：四位年-两位月-两位日；只要求前 30 行内出现一次。
_DATE_RE = re.compile(r"\d{4}-\d{2}-\d{2}")

# D01 要求的一级标题行：按 CommonMark 允许 0~3 个前导空格，后接 `# `。
_D01_H1_RE = re.compile(r"^ {0,3}# ")

# T01 要抓的模板占位符：`{{...}}`，花括号内不含花括号。
_PLACEHOLDER_RE = re.compile(r"\{\{[^{}]*\}\}")

# 草稿本相对文档根的路径。它在 doc_common.BUILTIN_EXCLUDES 里被排除，
# 不会进入 `ctx.md_files()`，所以 M09 作为项目级规则直接盯这个固定路径。
DRAFT_DOC = _ZH_PROFILE["memory_scratch"]

# 检查文档的范围：相对文档根的通配模式，C01 / C02 只看这些文档。
CHECK_DOC_GLOB = _ZH_PROFILE["check_doc_glob"]

# 检查文档里的问题编号：一个大写字母加若干数字（如 N13、A7）；
# STM32、GPIO2 这类多字母开头的词不算编号。
CHECK_ID_RE = re.compile(r"^[A-Z]\d+$")


def _blank_code(chunk):
    """把一段代码改写成等长的空格，换行原样保留。

    参数：chunk —— 要挖掉的文本片段（一段行内代码或一整行围栏 / 代码行）
    返回：str，与 chunk 等长；除换行外每个字符都换成空格
    """
    return "".join("\n" if ch == "\n" else " " for ch in chunk)


def _is_closing_fence(line, fence):
    """判断一行是不是 fence 围栏的闭合行。

    闭合行要求：最多 3 个前导空格、与开启围栏同字符、长度不短于开启围栏，
    且其后只剩空白。带信息串的行（如 "```js"）不是闭合行。闭合行的缩进与
    开启行无关——按 CommonMark，任何围栏都允许 0~3 个前导空格的闭合行。

    参数：line  —— 待判断的一行
    参数：fence —— 开启围栏串（如 "```"）
    返回：bool，是闭合行时为 True
    """
    match = re.match(r"^( {0,3})(%s+)\s*$" % re.escape(fence[0]), line)
    return match is not None and len(match.group(2)) >= len(fence)


def strip_fences(text):
    """把围栏代码块（含围栏行）换成等长的空格，保留行内代码原文。

    这是 `strip_code` 的前半段，单独拿出来给 `headings` 用：按 CommonMark，
    标题文字保留行内代码的内容，反引号由 `slugify` 丢掉，这样算出的锚点才与
    GitHub 一致（`## 函数 `foo()`` 的锚点是 `#函数-foo`）。扫描规则见
    `strip_code`；结果与原文等长、换行位置不变，行号可以直接沿用。

    参数：text —— 文档全文（换行已统一为 \\n）
    返回：str，围栏代码块内容（含围栏行）全部变成空格后的文本；行内代码原样保留
    """
    lines = []
    fence = None   # 当前代码块的开启围栏串（如 "```"），None 表示不在代码块里
    for line in text.split("\n"):
        if fence is None:
            match = _FENCE_RE.match(line)
            if match is not None:
                fence = match.group(2)
                lines.append(_blank_code(line))
            else:
                lines.append(line)
        else:
            if _is_closing_fence(line, fence):
                fence = None
            lines.append(_blank_code(line))
    return "\n".join(lines)


def strip_code(text):
    """把围栏代码块（含围栏行）与行内代码换成等长的空格。

    先按行扫一遍围栏代码块：最多 3 个前导空格后连续三个及以上的反引号或
    波浪号开始（开启行可以带信息串），到同字符、长度不短于开启围栏、前导空白
    0~3 格且其后只剩空白的整行围栏为止，连围栏行一起挖掉；没有闭合围栏时一直
    挖到文档末尾（闭合行的缩进与开启行无关）。缩进 4 格及以上的反引号行是
    缩进代码块，不按围栏处理。剩下的文本里再把同一段落内成对反引号夹住的行内
    代码挖掉（空行是段落边界，不跨空行配对）。结果与原文等长、换行位置不变，
    所以可以直接沿用原来的行号、列号做后续判断。后面的规则凡是要「跳过代码」
    都用它，不要各写一套；需要保留行内代码内容的场景（如标题文字）用
    `strip_fences`。

    参数：text —— 文档全文（换行已统一为 \\n）
    返回：str，代码内容全部变成空格后的文本
    """
    joined = strip_fences(text)
    return _INLINE_CODE_RE.sub(lambda match: _blank_code(match.group(0)), joined)


def headings(text):
    """列出代码块之外的全部标题。

    基于 `strip_fences`（只挖围栏代码块、保留行内代码），因此标题文字里的
    行内代码会原样保留——这与 CommonMark 一致，`heading_slugs` 算锚点时才不会
    丢掉代码内容。

    参数：text —— 文档全文
    返回：list[tuple]，每项是 (级别, 标题文字, 行号)：级别 1~6，行号从 1 起，
          标题文字去掉了首尾空白与行尾的 #；顺序与原文一致
    """
    found = []
    for no, line in enumerate(strip_fences(text).split("\n"), 1):
        match = _HEADING_RE.match(line)
        if match is not None:
            found.append((len(match.group(1)), match.group(2), no))
    return found


def section_body(text, title, level=2):
    """求某个标题下正文的行号范围。

    正文从标题行的下一行开始，到下一个同级或更高级标题的上一行为止；
    更低级的子标题算在正文里。

    参数：text  —— 文档全文
    参数：title —— 标题文字（不含 #，按去掉首尾空白后的原文精确匹配）
    参数：level —— 标题级别，默认 2（二级标题）
    返回：tuple | None，(首行, 末行)，均从 1 起且都含，不含标题行本身；
          正文为空时末行 = 首行 − 1；找不到标题时为 None
    """
    lines = strip_code(text).rstrip("\n").split("\n")
    found = headings(text)
    heading_line = None
    for head_level, head_title, no in found:
        if head_level == level and head_title == title:
            heading_line = no
            break
    if heading_line is None:
        return None
    start = heading_line + 1
    end = len(lines)
    for head_level, _head_title, no in found:
        if no > heading_line and head_level <= level:
            end = no - 1
            break
    if end < start:
        end = start - 1
    return (start, end)


def _prof(prof=None):
    """取语言剖面；None 时回落到默认语言（中文）的剖面。

    模块级辅助函数（`memory_chapters` / `memory_entries` / `progress_entries`
    等）保留「只传 text」的老调用方式，默认按中文工作；规则函数总是显式传入
    `LintContext.profile`，英文项目才能按英文章节名、路径与正则识别。剖面是
    浅拷贝的普通字典，这里只读，不修改。

    参数：prof —— 语言剖面字典；None 表示使用 `doc_common.profile()`（zh）
    返回：dict，可直接读取的剖面
    """
    return prof if prof is not None else doc_common.profile()


def _is_required_chapter(title, prof=None):
    """判断一个二级标题是否属于经验记忆的必备章（按标题前缀识别）。

    必备章由语言剖面给出：中文是使用说明 / 目录索引 / 主题路由表 / 用户设定，
    英文是 How to use / Contents / Topic routing / User settings。

    参数：title —— 标题文字（不含 #）
    参数：prof  —— 语言剖面；None 时用中文剖面
    返回：bool，以剖面里任一必备章前缀开头时为 True
    """
    prof = _prof(prof)
    return any(title.startswith(prefix) for prefix in prof["experience_chapters"])


def _find_chapter(text, prefix):
    """按二级标题前缀找一个章节，返回它的完整标题、标题行号与正文范围。

    真实文档的标题常带括号说明（如「主题路由表（按场景跳转）」），而
    `section_body` 按完整标题精确匹配，所以先用 `headings` 找到完整标题，
    再把它交给 `section_body`。同前缀有多个标题时取第一个。

    参数：text   —— 文档全文
    参数：prefix —— 二级标题的前缀（如「目录索引」）
    返回：tuple | None，(完整标题, 标题行号, (正文首行, 正文末行))；
          找不到时为 None
    """
    for level, title, no in headings(text):
        if level == 2 and title.startswith(prefix):
            return (title, no, section_body(text, title, level=2))
    return None


def find_chapter(text, prefix):
    """公开的按前缀查找二级章节，返回 `(完整标题, 标题行号, 正文范围)`。

    与 `_find_chapter` 行为一致；`doc_hooks` 等外部模块用这个公开入口，
    不直接依赖下划线私有函数。找不到时返回 None。
    """
    return _find_chapter(text, prefix)


def memory_chapters(text, prof=None):
    """列出经验记忆的主题章节：必备章之外的二级标题。

    必备章按语言剖面识别：中文四章 / 英文四章，其余 H2 都是主题章节。

    参数：text —— 文档全文
    参数：prof —— 语言剖面；None 时用中文剖面
    返回：list[tuple]，每项是 (章节标题, 章节标题行号)，顺序与原文一致
    """
    prof = _prof(prof)
    chapters = []
    for level, title, no in headings(text):
        if level != 2 or _is_required_chapter(title, prof):
            continue
        chapters.append((title, no))
    return chapters


def memory_entries(text, prof=None):
    """列出经验记忆各主题章节里的条目及其行号范围。

    条目从匹配剖面 `memory_entry_re` 的行起（中文全角冒号 / 英文 ASCII 冒号），
    到下一个条目或章节正文末尾为止；章节正文本身止于下一个二级及更高级标题
    的上一行，因此这里只按条目起点切分。代码块里形似条目的行先被
    `strip_code` 挖掉，不参与识别。

    参数：text —— 文档全文
    参数：prof —— 语言剖面；None 时用中文剖面
    返回：list[tuple]，每项是 (章节标题, 条目首行行号, 条目末行行号)；
          行号从 1 起且都含，按原文顺序排列
    """
    prof = _prof(prof)
    lines = strip_code(text).split("\n")
    entries = []
    entry_re = prof["memory_entry_re"]
    for title, _no in memory_chapters(text, prof):
        body = section_body(text, title, level=2)
        if body is None:
            continue
        starts = [line_no for line_no in range(body[0], body[1] + 1)
                  if entry_re.match(lines[line_no - 1])]
        for index, entry_start in enumerate(starts):
            if index + 1 < len(starts):
                entry_end = starts[index + 1] - 1
            else:
                entry_end = body[1]
            entries.append((title, entry_start, entry_end))
    return entries


def _match_progress_entry(line, prof=None, language=None):
    """识别一行进度条目，返回编号与是否为旧写法。

    按剖面 `progress_entry_res` 的顺序匹配：中文剖面是「全角括号 → 半角括号
    → 旧冒号」三条，前两条是统一写法；英文剖面只有半角括号一条。旧写法只在
    中文剖面里存在，英文剖面绝不能把正常条目误判成旧格式——否则英文项目
    每条进度都会收到一条假 warning。

    参数：line     —— 一行原文（不含换行）
    参数：prof     —— 语言剖面；None 时用中文剖面
    参数：language —— 语言代码；None 时按默认语言（zh）判断旧写法
    返回：tuple | None，(编号, 是否旧写法)；不是条目行时为 None
    """
    prof = _prof(prof)
    if language is None:
        language = doc_common.DEFAULT_LANGUAGE
    patterns = prof["progress_entry_res"]
    for index, pattern in enumerate(patterns):
        match = pattern.match(line)
        if match is not None:
            old_format = language == "zh" and index == len(patterns) - 1
            return (int(match.group(1)), old_format)
    return None


def progress_entries(text, prof=None, language=None):
    """列出进度记忆「已执行」一章里的条目及其行号范围。

    章节按剖面 `completed_title` 定位（中文「已执行」、英文 Completed；真实
    标题可能带说明后缀）。条目从匹配剖面 `progress_entry_res` 的行起，到下一个
    条目或该章正文末尾为止；正文本身止于下一个二级及更高级标题的上一行，所以
    最后一个条目一直算到正文末尾。代码块里形似条目的行先被 `strip_code` 挖掉，
    不参与识别。

    参数：text     —— 进度记忆全文
    参数：prof     —— 语言剖面；None 时用中文剖面
    参数：language —— 语言代码，用于区分旧冒号写法；None 时按默认语言（zh）
    返回：list[tuple]，每项是 (编号, 是否旧写法, 首行行号, 末行行号)；行号从
          1 起且都含，按原文顺序排列；找不到已执行章时返回空列表
    """
    prof = _prof(prof)
    chapter = _find_chapter(text, prof["completed_title"])
    if chapter is None or chapter[2] is None:
        return []
    body_start, body_end = chapter[2]
    lines = strip_code(text).split("\n")
    starts = []
    for line_no in range(body_start, body_end + 1):
        matched = _match_progress_entry(lines[line_no - 1], prof, language)
        if matched is not None:
            starts.append((line_no,) + matched)
    entries = []
    for index, (start, number, old_format) in enumerate(starts):
        if index + 1 < len(starts):
            end = starts[index + 1][0] - 1
        else:
            end = body_end
        entries.append((number, old_format, start, end))
    return entries


def _clean_link_target(raw):
    """去掉链接目标里的尖括号包裹与可选的 "标题"，得到目标原文。

    目标有两种合法写法：`<带 空格的路径>` 后面可以再跟一个 `"标题"`；或
    不带尖括号的普通目标，后面以空白分隔 `"标题"`。第一种原样保留 `<>` 内的
    全部字符（含空格）；第二种只取第一个空白分隔的词。

    参数：raw —— 链接括号里的原文（如 `<e f.md#x> "标题"`、`b.md`）
    返回：str，目标原文（如 `e f.md#x`、`b.md`）；括号为空时返回空串
    """
    raw = raw.strip()
    if raw.startswith("<"):
        end = raw.find(">")
        if end != -1:
            return raw[1:end]
    parts = raw.split(None, 1)
    return parts[0] if parts else ""


def _unbracketed_space_target(raw):
    """判断链接目标是否是「含空格却没有用尖括号包起来」的写法。

    合法写法有两种：`<带 空格的路径>`，或不带空格的目标后跟一个 "标题"。
    不带尖括号又含空格、且空格后面不是标题（引号或圆括号包着的）的属于写错
    的目标，调用方应提示改用尖括号或 `%20`，而不是拿被空格截断的路径去检查。

    参数：raw —— 链接括号里的原文（含可能的尖括号与标题）
    返回：bool，命中该写法时为 True
    """
    raw = raw.strip()
    if not raw or raw.startswith("<"):
        return False
    parts = raw.split(None, 1)
    if len(parts) < 2:
        return False
    return not parts[1].lstrip().startswith(('"', "'", "("))


def iter_links(text):
    """列出文档里代码块之外的全部行内链接与图片链接。

    判断基于 `strip_code` 的结果，因此围栏代码块与行内代码里的链接不会被算进来。
    方括号文字不参与解析，只取括号里的目标；目标保持原文（尖括号、百分号编码
    等都不动），只在最外层去掉 `< >` 与可选的 `"标题"`；原文另存在 `raw` 里，
    供需要区分写法的规则（L01）使用。目标里允许一层平衡圆括号。

    参数：text —— 文档全文（换行已统一为 \\n）
    返回：list[Link]，按出现顺序排列，每项是 (行号, 目标原文, 括号内原文)
    """
    stripped = strip_code(text)
    found = []
    for match in _LINK_RE.finditer(stripped):
        line = stripped.count("\n", 0, match.start()) + 1
        raw = match.group(1)
        found.append(Link(line=line, target=_clean_link_target(raw), raw=raw))
    return found


def split_target(target):
    """把链接目标拆成路径部分与锚点，两边都去掉首尾空白。

    只按第一个 `#` 拆分：之前是路径部分，之后是锚点。没有 `#` 时锚点是空串。

    参数：target —— 链接目标的原文（如 `b.md#小节`、`#纯锚点`、`b.md`）
    返回：tuple[str, str]，(路径部分, 锚点)
    """
    path_part, _sep, anchor = target.partition("#")
    return (path_part.strip(), anchor.strip())


def is_external(target):
    """判断链接目标是否不需要做本地文件检查。

    以下三种算外部链接：以 `http://`、`https://`、`mailto:` 开头（不区分大小写），
    以及没有路径部分（纯锚点或空目标）。

    参数：target —— 链接目标的原文
    返回：bool，需要跳过本地检查时为 True
    """
    path_part, _anchor = split_target(target)
    if not path_part:
        return True
    return path_part.lower().startswith(_EXTERNAL_PREFIXES)


def resolve_target(src_path, path_part):
    """把链接的路径部分解析成相对源文件所在目录的绝对路径。

    先做 URL 解码（`%20` → 空格等），再相对 `src_path` 所在目录求绝对路径并
    归一化。解码后以 `/` 开头的路径视为站点绝对路径，返回 None（不检查）——
    判断放在解码之后，`%2Fetc%2Fx` 这类目标也按绝对路径处理。目标以 `/` 结尾
    时保留结尾的分隔符，便于调用方识别目录目标。

    参数：src_path  —— 链接所在文档的路径（相对或绝对均可）
    参数：path_part —— 链接的路径部分（不含锚点，可带百分号编码）
    返回：str | None，目标的绝对路径；解码后以 / 开头时为 None
    """
    decoded = urllib.parse.unquote(path_part)
    if decoded.startswith("/"):
        return None
    base = os.path.dirname(os.path.abspath(src_path))
    resolved = os.path.normpath(os.path.join(base, decoded))
    if decoded.endswith("/") and not resolved.endswith(os.sep):
        resolved += os.sep
    return resolved


def slugify(title):
    """按 GitHub 的标题锚点规则把标题文字变成 slug。

    规则：转小写；只保留字母、数字、`_`、空格与 `-`（中文等其他字符按字母
    处理，全角标点会被去掉）；每个空白字符换成一个 `-`。

    参数：title —— 标题文字（不含 #）
    返回：str，slug（如 `用户设定优先级最高冲突时以此为准`、`js脚本接口`）
    """
    kept = []
    for ch in title.lower():
        if ch.isalnum() or ch in "_-":
            kept.append(ch)
        elif ch.isspace():
            kept.append("-")
    return "".join(kept)


def heading_slugs(text):
    """列出代码块之外全部标题的 slug 与行号。

    同一个 slug 重复出现时，从第二次起依次加 `-1`、`-2`；若加出的 slug 仍然
    撞车则继续加，保证每个标题都有唯一的 slug。标题的识别交给 `headings`，
    因此代码块里的 `#` 行不会被当成标题。

    参数：text —— 文档全文
    返回：dict[str, int]，slug -> 标题行号（从 1 起）
    """
    slugs = {}
    for _level, title, line in headings(text):
        base = slugify(title)
        slug = base
        if slug in slugs:
            suffix = 1
            while "%s-%d" % (base, suffix) in slugs:
                suffix += 1
            slug = "%s-%d" % (base, suffix)
        slugs[slug] = line
    return slugs


def _path_key(path):
    """路径比较用的键：绝对路径、normpath，再用 normcase 统一大小写。

    Windows 的文件系统不区分大小写，链接里写 `Readme.MD`、磁盘上是
    `README.md` 时两者指向同一文件；`normcase` 在 Linux / macOS 上不做改动。
    路径集合与「相等」判断一律用本函数比较，不要直接比字符串。

    参数：path —— 文件路径（相对或绝对均可）
    返回：str，比较用的键
    """
    return os.path.normcase(os.path.normpath(os.path.abspath(path)))


def linked_files(ctx):
    """从文档根的 index.md 出发，沿相对链接求可达的文档集合。

    以 `<文档根>/index.md` 为起点做广度优先搜索。只有「文档根下、真实存在、
    未被排除的 `.md`」才会进入返回值并继续展开——被排除的文件既不读取内容，
    也不展开；解析出来但不存在的、非 `.md` 的、文档根外的、命中排除项的目标
    一律丢弃。链接目标先用 `resolve_target` 解析（URL 解码、相对源文件目录；
    站点绝对路径返回 None 时跳过），再用 `os.path.normpath` 归一化后去重。

    索引不可用时返回 None（「无法判断」信号）：`index.md` 不存在、被排除项
    排除，或它无法按 UTF-8 解码（`ctx.text` 返回 None，同时框架会登记一条
    READ warning）。调用方见到 None 应跳过检查，不要把「索引读不出来」误报成
    「所有文档都不可达」。反过来，索引能读但一个链接都没有时返回只含起点
    index.md 的集合，调用方应照常把其余的文档判为不可达。

    参数：ctx —— 检查上下文（提供文档根、配置、内容缓存）
    返回：set[str] | None，可达文档路径的比较键（见 `_path_key`，至少含起点
          index.md）；索引不可用时为 None
    """
    start = os.path.normpath(os.path.join(ctx.docs_root, "index.md"))
    if not os.path.isfile(start):
        return None
    rel_docs = ctx.rel_docs(start)
    if rel_docs is None or doc_common.is_excluded(rel_docs, ctx.config):
        return None   # 索引本身被排除：不读它的内容，也无法判断可达性
    if ctx.text(start) is None:
        return None
    seen = {_path_key(start)}
    queue = [start]
    while queue:
        current = queue.pop(0)
        text = ctx.text(current)
        if text is None:
            continue
        for link in iter_links(text):
            if is_external(link.target):
                continue
            path_part, _anchor = split_target(link.target)
            target = resolve_target(current, path_part)
            if target is None:   # 站点绝对路径（含解码后才成为绝对路径的）
                continue
            target = os.path.normpath(target)
            target_key = _path_key(target)
            if (target_key in seen or not target.endswith(".md")
                    or not os.path.isfile(target)):
                continue
            target_rel = ctx.rel_docs(target)
            if target_rel is None or doc_common.is_excluded(target_rel, ctx.config):
                continue
            seen.add(target_key)
            queue.append(target)
    return seen


def is_linked_by_any(ctx, path):
    """判断 `path` 是否被别的（未排除的）.md 文档链接到。

    遍历 `ctx.md_files()` 中除它自己以外的文档，逐个解析行内链接：外部链接、
    纯锚点、站点绝对路径跳过；解析结果与 `path` 都用 `_path_key` 归一化
    （含 Windows 大小写不敏感）后比较。目标是目录或其他扩展名时不会等于
    `.md` 文件路径，自然跳过。

    参数：ctx  —— 检查上下文（提供文档清单与内容缓存）
    参数：path —— 待判断文件的路径（相对或绝对均可）
    返回：bool，有别的文档链接到它时为 True；文件链接自己不算
    """
    target = _path_key(path)
    for other in ctx.md_files():
        if _path_key(other) == target:   # 不算它自己链接自己
            continue
        text = ctx.text(other)
        if text is None:
            continue
        for link in iter_links(text):
            if is_external(link.target):
                continue
            path_part, _anchor = split_target(link.target)
            resolved = resolve_target(other, path_part)
            if resolved is not None and _path_key(resolved) == target:
                return True
    return False


def _l01(ctx, path=None):
    """L01 相对链接目标存在：每个链接去掉锚点后的文件或目录是否存在。

    跳过外部链接（http(s)、mailto）、纯锚点、以 `/` 开头的站点绝对路径
    （包括 URL 解码后才是绝对路径的目标）。目标相对链接所在文档的目录解析，
    先做 URL 解码再 `os.path.exists`。目标是排除项（资料/、res/、模板等）里的
    文件时照常检查——排除项只排除检查对象，不排除「目标是否存在」这个路径判断
    （设计 5.6）。目标含空格却没有用 `<...>` 包起来时，报「请用尖括号或 %20」
    的提示，而不是拿被空格截断的路径去检查。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：缺失的每个目标一条 (链接所在行, 说明, "error")
    """
    if path is None:
        return
    text = ctx.text(path)
    if text is None:
        return
    for link in iter_links(text):
        if is_external(link.target):
            continue
        if _unbracketed_space_target(link.raw):
            # 含空格的目标没加尖括号：CommonMark 会在空格处截断，按截断后的路径
            # 报「不存在」会误导人，这里直接给出正确写法。
            yield (link.line, ctx.t("lint.l01.unbracketed",
                                    raw=link.raw.strip()), "error")
            continue
        path_part, _anchor = split_target(link.target)
        target_path = resolve_target(path, path_part)
        if target_path is None:   # 站点绝对路径（含解码后才成为绝对路径的）
            continue
        if not os.path.exists(target_path):
            yield (link.line, ctx.t("lint.l01.missing", path=path_part), "error")


def _l02(ctx, path=None):
    """L02 锚点可解析：`#锚点` 能否对上目标文件某个标题的 slug。

    只看锚点非空的链接。带路径部分时：目标是站点绝对路径、不存在就跳过
    （L01 已经报过）；目标是被排除的文件或不是 `.md` 就跳过（不读它的内容）；
    否则用目标文件的标题 slug 核对。不带路径部分（纯锚点）时用当前文件的
    标题 slug 核对。锚点先做 URL 解码，再与 slug 精确比较。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：对不上的每个锚点一条 (链接所在行, 说明, "error")
    """
    if path is None:
        return
    text = ctx.text(path)
    if text is None:
        return
    current_slugs = None   # 当前文件的 slug 表，首次用到纯锚点时才算并缓存
    cache = {}             # 目标绝对路径 -> 它的 slug 表
    for link in iter_links(text):
        path_part, anchor = split_target(link.target)
        if not anchor:
            continue
        if not path_part:
            if current_slugs is None:
                current_slugs = heading_slugs(text)
            slugs = current_slugs
        else:
            target_path = resolve_target(path, path_part)
            if target_path is None or not os.path.exists(target_path):
                continue
            rel_docs = ctx.rel_docs(target_path)
            if rel_docs is not None and doc_common.is_excluded(rel_docs, ctx.config):
                continue
            if not target_path.endswith(".md") or not os.path.isfile(target_path):
                continue
            if target_path not in cache:
                target_text = ctx.text(target_path)
                cache[target_path] = None if target_text is None else heading_slugs(target_text)
            slugs = cache[target_path]
            if slugs is None:
                continue
        if urllib.parse.unquote(anchor) not in slugs:
            yield (link.line, ctx.t("lint.l02.bad_anchor", anchor=anchor), "error")


def _m01(ctx, path=None):
    """M01 经验条目格式：主题章节里顶格的 `- ` 行必须以日期开头。

    只对剖面的 `memory_experience` 生效。四个必备章不算主题章节，里面的列表不受约束。
    判断基于 `strip_code` 的结果，代码块与行内代码里的 `- ` 行不会被误报。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每个格式不对的顶格列表项一条 (所在行, 说明, "error")
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_experience"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    lines = strip_code(text).split("\n")
    entry_re = ctx.profile["memory_entry_re"]
    for title, _no in memory_chapters(text, ctx.profile):
        body = section_body(text, title, level=2)
        if body is None:
            continue
        for line_no in range(body[0], body[1] + 1):
            line = lines[line_no - 1]
            if line.startswith("- ") and entry_re.match(line) is None:
                yield (line_no, ctx.t("lint.m01.bad_entry", title=title), "error")


def _m02(ctx, path=None):
    """M02 经验条目带判据：每个条目（含缩进续行）里至少有一个判据关键词。

    只对剖面的 `memory_experience` 生效。关键词取 `config["memory_keywords"]`（默认八个
    词，可在配置里替换）；条目范围由 `memory_entries` 给出，范围里的续行、
    子列表都算在条目内。`memory_keywords` 配成空列表时任何关键词都命中不了，
    因此所有条目都会被报「缺少判据」——这是配置的意图（等于要求每条都写判据），
    不是规则失灵。

    参数：ctx  —— 检查上下文（提供配置里的 memory_keywords）
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每个缺判据的条目一条 (条目首行, 说明, "warning")
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_experience"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    keywords = ctx.config.get("memory_keywords") or []
    lines = text.split("\n")
    for _title, start, end in memory_entries(text, ctx.profile):
        body = "\n".join(lines[start - 1:end])
        if not any(keyword in body for keyword in keywords):
            yield (start, ctx.t("lint.m02.missing_criteria"), "warning")


def _m03(ctx, path=None):
    """M03 章节 ↔ 目录索引同步：每个主题章节都在目录索引里有锚点链接。

    只对剖面的 `memory_experience` 生效。「目录索引」按二级标题前缀定位（真实标题可能
    带说明后缀）；其正文里一条纯锚点链接 `#<章节 slug>` 就满足要求。锚点先
    做 URL 解码再与 `slugify(章节标题)` 比较，与 L02 的口径一致。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每个没有登记的主题章节一条 (章节标题行, 说明, "error")
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_experience"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    index = _find_chapter(text, ctx.profile["index_title"])
    if index is None or index[2] is None:
        return
    start, end = index[2]
    anchors = set()
    for link in iter_links(text):
        if not start <= link.line <= end:
            continue
        path_part, anchor = split_target(link.target)
        if path_part or not anchor:   # 只认纯锚点链接
            continue
        anchors.add(urllib.parse.unquote(anchor))
    for title, no in memory_chapters(text, ctx.profile):
        slug = slugify(title)
        if slug not in anchors:
            yield (no, ctx.t("lint.m03.missing_index", title=title, slug=slug), "error")


def _is_separator_row(cells):
    """判断路由表的一行是不是分隔行。

    分隔行的每个非空单元格去掉两端用于对齐的冒号后，只由 `-` 组成：既支持
    `| --- | --- |`，也支持 `|:---|:---:|---:|` 这类带对齐标记的写法。
    至少有一个非空单元格才算分隔行。

    参数：cells —— 已去掉首尾空白、但可能保留首尾空串的单元格列表
    返回：bool，是分隔行时为 True
    """
    filled = [cell for cell in cells if cell]
    if not filled:
        return False
    for cell in filled:
        core = cell.strip(":")
        if not core or set(core) != {"-"}:
            return False
    return True


def _row_matches_any_title(cells, titles):
    """判断路由表的一行能否对上现有二级标题。

    每个单元格再按 `、` `，` `,` 拆成若干项，去掉首尾空白；只要有一项是某个
    二级标题的前缀（相等也算），这一行就算通过。

    参数：cells  —— 单元格列表（已去掉首尾空白）
    参数：titles —— 全部二级标题的文字
    返回：bool，至少有一项匹配时为 True
    """
    for cell in cells:
        for item in re.split(r"[、，,]", cell):
            item = item.strip()
            if item and any(title.startswith(item) for title in titles):
                return True
    return False


def _m04(ctx, path=None):
    """M04 路由表可解析：路由表的每一行都能对应到现有二级章节。

    只对剖面的 `memory_experience` 生效。「主题路由表」按二级标题前缀定位，正文范围由
    `section_body` 给出。逐行看以 `|` 开头的行：第一行当表头跳过，分隔行
    （单元格去掉对齐冒号后全由 `-` 组成）跳过；其余行只要有一个单元格（按
    `、` `，` `,` 拆开）是某个二级标题的前缀就算通过。

    口径说明：本规则只把二级标题（H2）当作可匹配的章节。用三级标题（H3）
    组织章节的文档不在本规则口径内（是否扩展到 H3 属计划层面的决定，交用户）。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每个对不上的表格行一条 (所在行, 说明, "warning")
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_experience"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    route = _find_chapter(text, ctx.profile["routing_title"])
    if route is None or route[2] is None:
        return
    start, end = route[2]
    lines = strip_code(text).split("\n")
    titles = [title for level, title, _no in headings(text) if level == 2]
    first_row = True   # 章节里遇到的第一个表格行是表头
    for line_no in range(start, end + 1):
        line = lines[line_no - 1]
        if not line.startswith("|"):
            continue
        if first_row:
            first_row = False
            continue
        cells = [cell.strip() for cell in line.split("|")]
        if _is_separator_row(cells):
            continue
        if not _row_matches_any_title(cells, titles):
            yield (line_no, ctx.t("lint.m04.bad_route_row"), "warning")


def _m05(ctx, path=None):
    """M05 进度条目与编号：编号重复、编号变大、旧写法三类问题。

    只对剖面的 `memory_progress` 的 `completed_title` 一章生效。按出现顺序过一遍
    `progress_entries`：编号与前面出现过的重复 → 在该条首行报 error（优先于
    其他判断）；编号比上一条大 → 在该条首行报 warning；旧写法 → 在该条首行
    报 warning。编号与旧写法两类问题可以同时命中同一条。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每条问题一行 (条目首行, 说明, 级别)
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_progress"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    seen = set()      # 已经出现过的编号
    previous = None   # 上一条的编号，用来判断是否变大
    for number, old_format, start, _end in progress_entries(
            text, ctx.profile, ctx.language):
        if number in seen:
            yield (start, ctx.t("lint.m05.duplicate", number=number), "error")
        elif previous is not None and number > previous:
            yield (start, ctx.t("lint.m05.increasing", number=number,
                                previous=previous), "warning")
        if old_format:
            yield (start, ctx.t("lint.m05.old_format"), "warning")
        seen.add(number)
        previous = number


def _m06(ctx, path=None):
    """M06 已执行条数：进度记忆「已执行」的条目数不超过上限。

    项目级规则：只在全量模式下跑，且只有 `记忆/进度记忆.md` 在
    `ctx.md_files()` 里时才检查。条目数超过 `limits.progress_entries`
    （默认 100）→ 报一条没有行号的 warning，发现附带进度记忆的绝对路径。

    参数：ctx  —— 检查上下文（提供文档清单与配置里的上限）
    参数：path —— 本规则是项目级规则，不看这个参数
    产出：至多一条 (进度记忆绝对路径, None, 说明, "warning")
    """
    target = os.path.normpath(os.path.join(ctx.docs_root,
                                           *ctx.profile["memory_progress"].split("/")))
    if target not in {os.path.normpath(item) for item in ctx.md_files()}:
        return
    text = ctx.text(target)
    if text is None:
        return
    limit = (ctx.config.get("limits") or {}).get("progress_entries", 100)
    count = len(progress_entries(text, ctx.profile, ctx.language))
    if count > limit:
        yield (target, None,
               ctx.t("lint.m06.too_many", count=count, limit=limit), "warning")


def _m07(ctx, path=None):
    """M07 单条进度体量：单条进度条目的行数不超过上限。

    只对剖面的 `memory_progress` 的 `completed_title` 一章生效。条目行数是「末行 − 首行 + 1」，
    行号按 `text.splitlines()` 的结果计（文件末尾因换行产生的空串不算一行）。
    超过 `limits.progress_entry_lines`（默认 60）→ 在该条首行报 warning，
    说明里提示把细节下沉到检查文档 / 任务文档。

    参数：ctx  —— 检查上下文（提供配置里的上限）
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每个超长条目一条 (条目首行, 说明, "warning")
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_progress"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    limit = (ctx.config.get("limits") or {}).get("progress_entry_lines", 60)
    for number, _old_format, start, end in progress_entries(
            text, ctx.profile, ctx.language):
        count = end - start + 1
        if count > limit:
            yield (start, ctx.t("lint.m07.too_long", number=number,
                                count=count, limit=limit), "warning")


def _m08(ctx, path=None):
    """M08 经验记忆体量：全文行数与单个二级章节正文行数不超过上限。

    只对剖面的 `memory_experience` 生效。全文行数按 `text.splitlines()` 计，超过
    `limits.memory_total_lines`（默认 2000）→ 报一条没有行号的 warning；
    某个二级章节的正文行数（首行到末行，含空行）超过
    `limits.memory_chapter_lines`（默认 400）→ 在该章节标题行报 warning。

    参数：ctx  —— 检查上下文（提供配置里的上限）
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：全文超限一条 (None, …)；每章超限一条 (章节标题行, …)
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_experience"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    limits = ctx.config.get("limits") or {}
    total_max = limits.get("memory_total_lines", 2000)
    chapter_max = limits.get("memory_chapter_lines", 400)
    total = len(text.splitlines())
    if total > total_max:
        yield (None, ctx.t("lint.m08.total_too_long", total=total, limit=total_max), "warning")
    for level, title, no in headings(text):
        if level != 2:
            continue
        body = section_body(text, title, level=2)
        if body is None:
            continue
        count = body[1] - body[0] + 1
        if count > chapter_max:
            yield (no, ctx.t("lint.m08.chapter_too_long",
                             title=title, count=count, limit=chapter_max), "warning")


def git_output(project_root, *args):
    """在项目根目录跑一条 git 命令，返回退出码与标准输出 / 标准错误。

    命令统一拼成 `git -C <项目根> --no-optional-locks <args…>`：`-C` 保证
    不看调用者当前目录，`--no-optional-locks` 关掉 git 对索引的可选刷新，
    让检查过程保持只读。标准输出与标准错误都按 UTF-8 解码，遇到无法解码的
    字节替换成占位符，不抛异常——调用方要区分「不是仓库」与「git 故障」
    （如 dubious ownership）时需要 stderr 里的原因。

    参数：project_root —— 项目根目录（git 的 -C 目标）
    参数：*args        —— git 子命令及其参数（如 "ls-files", "--error-unmatch", "--", rel）
    返回：tuple，`(退出码, 标准输出文本, 标准错误文本)`；git 不在 PATH 时
          退出码为 127，两个输出都是空串
    """
    try:
        proc = subprocess.run(
            ["git", "-C", project_root, "--no-optional-locks"] + list(args),
            stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True, encoding="utf-8", errors="replace", timeout=10)
    except subprocess.TimeoutExpired:
        # git 在索引锁 / 网络文件系统 / 凭证提示下可能卡住；按命令失败处理，
        # 让调用方降级，而不是让 CLI 无限等待。
        return (124, "", "timeout")
    except OSError:   # git 不在 PATH 上：按「命令失败」处理，由调用方决定跳过
        return (127, "", "")
    return (proc.returncode, proc.stdout, proc.stderr)


def _m09(ctx, path=None):
    """M09 草稿本不入库：草稿本存在时，不应被 git 跟踪，并应被忽略。

    项目级规则：对象是 `<文档根>/记忆/草稿本.md`。文件不存在 → 不报（缺文件
    归 S01 管）。项目不在 git 工作树里（`git rev-parse --is-inside-work-tree`
    失败）→ 不报，因为没有 git 就无所谓「入库」。草稿本在项目根之外 → 不报，
    无法用项目根的 git 判断它的状态。其余情况按 git 的状态给出：

    - `git ls-files --error-unmatch` 成功（已被跟踪）→ error；
    - 否则 `git check-ignore -q` 失败（没有被 .gitignore 忽略）→ warning，
      提示存在被误提交的风险；
    - 已被忽略 → 不报。

    参数：ctx  —— 检查上下文（提供文档根与项目根）
    参数：path —— 本规则是项目级规则，不看这个参数
    产出：至多一条 (草稿本绝对路径, None, 说明, 级别)
    """
    target = os.path.join(ctx.docs_root, *ctx.profile["memory_scratch"].split("/"))
    if not os.path.isfile(target):
        return
    code, out, _err = git_output(ctx.project_root, "rev-parse", "--is-inside-work-tree")
    if code != 0 or out.strip() != "true":
        return
    rel = doc_common.rel_posix(target, ctx.project_root)
    if rel is None:   # 草稿本不在项目根下，无法用项目根的 git 判断
        return
    code, _out, _err = git_output(ctx.project_root, "ls-files", "--error-unmatch", "--", rel)
    if code == 0:
        yield (target, None, ctx.t("lint.m09.tracked"), "error")
        return
    code, _out, _err = git_output(ctx.project_root, "check-ignore", "-q", "--", rel)
    if code != 0:
        yield (target, None, ctx.t("lint.m09.not_ignored"), "warning")


def check_issue_ids(text):
    """列出检查文档里的问题编号：三级标题「### <编号> …」开头的编号。

    只认三级标题，编号取标题文字按空白切开的第一个词；只有它完全匹配
    `CHECK_ID_RE`（一个大写字母加数字）才算编号。代码块里的 `###` 行由
    `headings` 排除，不会被误算。

    参数：text —— 检查文档全文
    返回：list[tuple]，每项是 (编号, 标题行号)，行号从 1 起，按原文顺序排列
    """
    found = []
    for level, title, no in headings(text):
        if level != 3:
            continue
        words = title.split()
        if words and CHECK_ID_RE.match(words[0]):
            found.append((words[0], no))
    return found


def _is_check_doc(ctx, path):
    """判断一个文件是否属于 C01 / C02 的检查范围。

    两个规则的范围相同：相对文档根的路径命中剖面里的 `check_doc_glob`
    （中文 `代码检查/src/**`，英文 `code-review/src/**`）。

    参数：ctx  —— 检查上下文（用于求相对文档根的路径与取剖面）
    参数：path —— 待判断文件的绝对路径
    返回：bool，在检查文档范围内时为 True
    """
    rel_docs = ctx.rel_docs(path)
    if rel_docs is None:
        return False
    return match_any(rel_docs, (ctx.profile["check_doc_glob"],))


def _c01(ctx, path=None):
    """C01 检查文档编号唯一：同一个问题编号不应在三级标题里重复出现。

    只对剖面的 `check_doc_glob` 命中的文档生效。按出现顺序过一遍
    `check_issue_ids`：第一次出现只登记；第二次及以后在那一行报 error。
    这样重复时报告的是后出现的标题，指向真正需要改名的那一处。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每个重复出现的编号一条 (重复标题行, 说明, "error")
    """
    if path is None or not _is_check_doc(ctx, path):
        return
    text = ctx.text(path)
    if text is None:
        return
    first_line = {}   # 编号 -> 首次出现的行号
    for issue_id, no in check_issue_ids(text):
        if issue_id in first_line:
            yield (no, ctx.t("lint.c01.duplicate", **{"id": issue_id},
                             line=first_line[issue_id]), "error")
        else:
            first_line[issue_id] = no


def _reference_candidates(line):
    """求一行里可能引用问题编号的候选文本。

    只认两种写法：
    - 表格行（以 `|` 开头）：第一列整个单元格（去掉首尾空白）；
    - 列表项（以 `- ` 开头）：去掉 `- ` 后按空白与 `：` `:` 切开的第一个词。
    其他位置（正文、标题等）一律不看，返回值里也就没有它们。

    参数：line —— 一行原文（不含换行）
    返回：list[str]，候选编号文本；不是表格行也不是列表项时为空列表
    """
    if line.startswith("|"):
        cells = line.split("|")
        if len(cells) < 2:
            return []
        return [cells[1].strip()]
    if line.startswith("- "):
        words = [word for word in re.split(r"[\s：:]+", line[2:].strip()) if word]
        return words[:1]
    return []


def _c02(ctx, path=None):
    """C02 决策项引用有效：决策项汇总里引用的编号必须能在本文档找到。

    只对剖面的 `check_doc_glob` 命中的文档生效。「决策项汇总」按二级标题前缀定位，
    正文范围由 `_find_chapter` 给出。逐行只看两种位置（见 `_reference_candidates`）：
    表格行的第一列，与 `- ` 列表项的第一个词；表格的第一行当表头、分隔行
    （单元格全由 `-` 组成）都跳过。候选文本完全匹配 `CHECK_ID_RE`、却不在
    本文档 `check_issue_ids` 给出的编号集合里 → 在那一行报 warning。
    正文里随口提到的编号（如「关联 N9」）不看。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每个引用不到的编号一条 (所在行, 说明, "warning")
    """
    if path is None or not _is_check_doc(ctx, path):
        return
    text = ctx.text(path)
    if text is None:
        return
    chapter = _find_chapter(text, ctx.profile["decision_title"])
    if chapter is None or chapter[2] is None:
        return
    known = {issue_id for issue_id, _no in check_issue_ids(text)}
    start, end = chapter[2]
    lines = strip_code(text).split("\n")
    first_row = True   # 章节里遇到的第一个表格行是表头
    for line_no in range(start, end + 1):
        line = lines[line_no - 1]
        if line.startswith("|"):
            if first_row:
                first_row = False
                continue
            cells = [cell.strip() for cell in line.split("|")]
            if _is_separator_row(cells):
                continue
        for candidate in _reference_candidates(line):
            if CHECK_ID_RE.match(candidate) and candidate not in known:
                yield (line_no, ctx.t("lint.c02.missing_ref",
                                      **{"id": candidate}), "warning")


def _s01(ctx, path=None):
    """S01 骨架完整性：24 项骨架文件里的 18 份 .md 是否都在。

    按固定路径逐项判断，不看排除项（设计 5.6 里唯一的例外）。index.md 与两份
    记忆文件缺失按 error 报，其余骨架文档缺失（含两个模板与草稿本）按 warning 报。

    参数：ctx  —— 检查上下文（提供文档根）
    参数：path —— 当前文件路径；本规则是项目级规则，不看这个参数
    产出：每份缺失文件一条 (本该在的绝对路径, None, 说明, 级别)
    """
    skeleton = ctx.profile["skeleton_files"]
    required = ctx.profile["required_skeleton"]
    for rel in skeleton:
        if not rel.endswith(".md"):
            continue
        doc_path = os.path.join(ctx.docs_root, *rel.split("/"))
        if os.path.isfile(doc_path):
            continue
        if rel in required:
            yield (doc_path, None, ctx.t("lint.s01.missing_required", path=rel), "error")
        else:
            yield (doc_path, None, ctx.t("lint.s01.missing", path=rel), "warning")


def _s02(ctx, path=None):
    """S02 经验记忆必备四章：四个二级标题前缀各出现一次。

    只对 `记忆/经验记忆.md` 生效；文件不存在或读不出来时不报（缺文件归 S01 管）。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：缺少的每一章一条 (None, 说明, "error")
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_experience"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    titles = [title for level, title, _no in headings(text) if level == 2]
    for chapter in ctx.profile["experience_chapters"]:
        if not any(title.startswith(chapter) for title in titles):
            yield (None, ctx.t("lint.s02.missing_chapter", chapter=chapter), "error")


def _s03(ctx, path=None):
    """S03 进度记忆三章与顺序：正在执行 / 计划执行 / 已执行按序出现。

    只对 `记忆/进度记忆.md` 生效；文件不存在或读不出来时不报（缺文件归 S01 管）。
    缺一章报一条 error；三章齐全但顺序不对也报一条 error。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：(None, 说明, "error") 若干条
    """
    if path is None or ctx.rel_docs(path) != ctx.profile["memory_progress"]:
        return
    text = ctx.text(path)
    if text is None:
        return
    chapters = ctx.profile["progress_chapters"]
    titles = [title for level, title, _no in headings(text) if level == 2]
    positions = []
    for chapter in chapters:
        if chapter not in titles:
            yield (None, ctx.t("lint.s03.missing_chapter", chapter=chapter), "error")
            return
        positions.append(titles.index(chapter))
    if positions != sorted(positions):
        yield (None, ctx.t("lint.s03.bad_order", chapters=" → ".join(chapters)), "error")


def _i01(ctx, path=None):
    """I01 索引可达性：每份文档都应能从 index.md 沿相对链接到达。

    index.md 不存在或无法解码时什么都不报：缺文件归 S01 管，读不出来由 READ
    伪规则给出 warning，不能把「索引不可用」误报成「所有文档都不可达」。其余
    情况以 `linked_files` 的结果为准，对 `ctx.md_files()` 里每个不可达的文件
    报一条 error。单文件模式的对应特例（未被任何文档链接到的提醒）在
    `lint_files` 里处理，不走本函数。

    参数：ctx  —— 检查上下文
    参数：path —— 当前文件路径；本规则是项目级规则，不看这个参数
    产出：每个不可达文件一条 (该文件绝对路径, None, 说明, "error")
    """
    linked = linked_files(ctx)
    if linked is None:   # 索引不存在或读不出来，无法判断
        return
    for doc in ctx.md_files():
        if _path_key(doc) not in linked:
            yield (doc, None, ctx.t(_I01_MESSAGE), "error")


def _is_task_registry_row(line):
    """任务导航表的数据行是否应跳过 I02 行宽预算。

    新模型一行要放需求 / 设计 / 用例 / 审核 / 计划五个链接，天然可能超过
    200 字符；这是数据行而不是索引正文，按行宽限制会逼用户拆行或删链接。
    只认以 `| TASK-` 开头的数据行，普通索引行与表头仍受预算约束。
    """
    return bool(re.match(r"^\s*\|\s*TASK-", line))


def _i02(ctx, path=None):
    """I02 索引体量预算：每个 index.md 的行长与全文体量不超过上限。

    只查文件名是 `index.md` 的文档（含各级子目录）。超过
    `limits.index_line_chars`（默认 200）字符的行按文件汇总成一条 warning，
    说明里写超长行数与最长行字符数；全文（字符数按 `len()` 计，不含换行）
    超过 `limits.index_file_chars`（默认 20000）字符时另报一条。

    参数：ctx  —— 检查上下文
    参数：path —— 当前文件路径；本规则是项目级规则，不看这个参数
    产出：每个超预算的 index.md 一到两条 (该文件绝对路径, None, 说明, "warning")
    """
    limits = ctx.config.get("limits") or {}
    line_max = limits.get("index_line_chars", 200)
    file_max = limits.get("index_file_chars", 20000)
    for doc in ctx.md_files():
        if os.path.basename(doc) != "index.md":
            continue
        text = ctx.text(doc)
        if text is None:
            continue
        lengths = [len(line) for line in text.split("\n")
                   if not _is_task_registry_row(line)]
        over = [length for length in lengths if length > line_max]
        if over:
            yield (doc, None, ctx.t("lint.i02.long_lines", count=len(over),
                                    limit=line_max, longest=max(over)), "warning")
        # 全文预算按全部行计算：TASK 数据行只是免行宽，不应绕过文件体量上限。
        total = sum(len(line) for line in text.split("\n"))
        if total > file_max:
            yield (doc, None, ctx.t("lint.i02.too_large",
                                    total=total, limit=file_max), "warning")


def _i03(ctx, path=None):
    """I03 归档阈值提醒：任务索引 / 进度记忆超过阈值时提示 AI 自动归档。

    项目级规则，只读计算归档计划（不写文件）：
    - 任务索引：已完成任务早于 `limits.task_archive_days`（默认 90）天，或主表
      超过 `limits.task_archive_keep`（默认 100）条 → 在任务索引报一条 warning；
    - 进度记忆：主文件「已执行」超过 `limits.progress_archive_keep`（默认 30）
      条 → 在进度记忆报一条 warning。
    消息里带 `doc-kit flow archive --apply`；按约定 AI 看到后自行运行，不需要
    用户手敲归档命令。阈值与日期判定由 doc_flow 的计划函数负责，这里延迟导入
    避免 doc_lint ←→ doc_flow 的模块级循环导入（doc_flow 顶层也导入 doc_lint）。

    参数：ctx  —— 检查上下文
    参数：path —— 项目级规则不使用这个参数
    产出：最多两条 (对应文件绝对路径, None, 说明, "warning")
    """
    if path is not None:
        return
    try:
        import doc_flow
    except ImportError:
        return
    task_plan = doc_flow.task_archive_plan(ctx.project_root, ctx.config)
    if task_plan["count"]:
        yield (task_plan["index_path"], None,
               ctx.t("lint.i03.task_archive",
                     count=task_plan["count"], days=task_plan["days"],
                     keep=task_plan["keep"]), "warning")
    progress_plan = doc_flow.progress_archive_plan(ctx.project_root, ctx.config)
    if progress_plan["count"]:
        yield (progress_plan["path"], None,
               ctx.t("lint.i03.progress_archive",
                     count=progress_plan["total"], keep=progress_plan["keep"]),
               "warning")


def match_any(rel, globs):
    """判断相对文档根的路径是否命中任一通配模式。

    分隔符先统一成 `/`，再交给 `doc_common.fnmatch_path` 整条匹配。模式语义
    与排除项一致：`**/` 匹配任意层（含零层）、`**` 匹配任意字符、`*` 不跨 `/`、
    `?` 匹配单个非 `/` 字符。

    参数：rel   —— 相对文档根的路径（/ 或 \\ 分隔均可）
    参数：globs —— 通配模式序列（如剖面的 d01_globs）
    返回：bool，命中任一模式时为 True
    """
    rel = doc_common.to_posix(rel)
    return any(doc_common.fnmatch_path(rel, pattern) for pattern in globs)


def _d01(ctx, path=None):
    """D01 文档头元信息：命中范围的文档要有 H1 标题与更新日期。

    只对剖面的 `d01_globs` 命中的文档生效。第一个非空行必须以 `# ` 开头（按
    CommonMark 允许最多 3 个前导空格），否则在首行报一条 warning；前 30 行里
    必须能匹配 `\\d{4}-\\d{2}-\\d{2}`（YYYY-MM-DD），否则也在首行报一条
    warning。两个问题各报各的，互不吞并。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：缺标题、缺日期各一条 (1, 说明, "warning")
    """
    if path is None:
        return
    rel_docs = ctx.rel_docs(path)
    if rel_docs is None or not match_any(rel_docs, ctx.profile["d01_globs"]):
        return
    text = ctx.text(path)
    if text is None:
        return
    lines = text.split("\n")
    first_line = None   # 第一个非空行（仅有空白也算空行）
    for no, line in enumerate(lines, 1):
        if line.strip():
            first_line = (no, line)
            break
    if first_line is None or _D01_H1_RE.match(first_line[1]) is None:
        yield (1, ctx.t("lint.d01.missing_h1"), "warning")
    if _DATE_RE.search("\n".join(lines[:30])) is None:
        yield (1, ctx.t("lint.d01.missing_date"), "warning")


def _t01(ctx, path=None):
    """T01 模板占位符残留：正文里不应留下 `{{占位符}}`。

    先 `strip_code` 挖掉围栏代码块与行内代码——代码里出现的 `{{...}}` 不算
    残留；再对剩下的正文逐处匹配 `\\{\\{[^{}]*\\}\\}`，每处报一条 warning，
    行号沿用原文档（strip_code 等长替换，行号不变）。单文件模式下项目根的
    `AGENTS.md` / `CLAUDE.md` 也会被检查，因此没被替换的 `{{DOCS_ROOT}}`
    能被发现。

    参数：ctx  —— 检查上下文
    参数：path —— 当前检查的文档绝对路径；None 时直接跳过
    产出：每处占位符一条 (所在行, 说明, "warning")
    """
    if path is None:
        return
    text = ctx.text(path)
    if text is None:
        return
    stripped = strip_code(text)
    for match in _PLACEHOLDER_RE.finditer(stripped):
        line = stripped.count("\n", 0, match.start()) + 1
        yield (line, ctx.t("lint.t01.placeholder", marker=match.group(0)), "warning")


# 按编号排列的规则元组；任务 4~10 逐批把规则加进来。
RULE_TABLE = (
    Rule("D01", "lint.rule.D01", "warning", "file", _d01),
    Rule("S01", "lint.rule.S01", "error", "project", _s01),
    Rule("S02", "lint.rule.S02", "error", "file", _s02),
    Rule("S03", "lint.rule.S03", "error", "file", _s03),
    Rule("I01", "lint.rule.I01", "error", "project", _i01),
    Rule("I02", "lint.rule.I02", "warning", "project", _i02),
    Rule("I03", "lint.rule.I03", "warning", "project", _i03),
    Rule("L01", "lint.rule.L01", "error", "file", _l01),
    Rule("L02", "lint.rule.L02", "error", "file", _l02),
    Rule("M01", "lint.rule.M01", "error", "file", _m01),
    Rule("M02", "lint.rule.M02", "warning", "file", _m02),
    Rule("M03", "lint.rule.M03", "error", "file", _m03),
    Rule("M04", "lint.rule.M04", "warning", "file", _m04),
    Rule("M05", "lint.rule.M05", "error", "file", _m05),
    Rule("M06", "lint.rule.M06", "warning", "project", _m06),
    Rule("M07", "lint.rule.M07", "warning", "file", _m07),
    Rule("M08", "lint.rule.M08", "warning", "file", _m08),
    Rule("M09", "lint.rule.M09", "error", "project", _m09),
    Rule("C01", "lint.rule.C01", "error", "file", _c01),
    Rule("C02", "lint.rule.C02", "warning", "file", _c02),
    Rule("T01", "lint.rule.T01", "warning", "file", _t01),
)

# 规则号 -> Rule。由 RULE_TABLE 生成；运行时顺序与 RULE_TABLE 一致。
RULES = {rule.id: rule for rule in RULE_TABLE}


class LintContext:
    """一次检查的上下文：路径、配置、级别，以及按路径缓存的内容与文档清单。

    属性：
        project_root —— 项目根的绝对路径；
        docs_root    —— 文档根的绝对路径；
        config       —— `doc_common.load_config` 返回的完整配置；
        language     —— 配置里的语言代码（缺失或非法时按 zh 处理）；
        profile      —— 该语言的语言剖面，规则读取章节名、路径与正则都从这里取；
        levels       —— 配置里的规则级别表，即 `config["rules"]`；
        read_findings —— 检查过程中登记的 READ 伪规则发现，元素是
                         `(绝对路径, None, 说明, "warning")`。

    规则函数通过本对象读取文件内容与文档清单，从而共享缓存、避免重复读盘；
    同时通过 `profile` 取得全部语言相关取值，避免规则里写死中文标题或路径。
    """

    def __init__(self, project_root, config):
        """建立上下文。

        参数：project_root —— 项目根目录（会转成绝对路径）
        参数：config       —— `doc_common.load_config` 返回的配置字典
        """
        self.project_root = os.path.realpath(os.path.abspath(project_root))
        self.config = config
        self.docs_root = os.path.realpath(
            doc_common.docs_root(self.project_root, config))
        self.language = doc_common.language_of(config)
        self.profile = doc_common.profile(self.language)
        self.levels = config.get("rules") or {}

        self.read_findings = []      # READ 伪规则发现：(绝对路径, None, 说明, "warning")
        self._texts = {}             # 绝对路径 -> str | None（None 表示解码失败）
        self._md_files = None        # 缓存：文档根下未排除的 .md 绝对路径清单

    def t(self, key, **kwargs):
        """按本项目语言取一条消息。

        参数：key    —— messages.MESSAGES 的键
        参数：kwargs —— 模板的命名参数
        返回：str，该语言的渲染结果
        """
        return messages.t(key, self.language, **kwargs)

    def text(self, path):
        """读取并缓存一份文档的内容（去 BOM、CRLF→LF）。

        解码失败时只登记一次 READ 发现并返回 None；同一路径再次调用直接取缓存，
        不会重复登记。规则拿到 None 时应自行跳过该文件。

        参数：path —— 文档路径（相对或绝对均可）
        返回：str（换行已统一为 \\n）或 None（读不出 / 不是 UTF-8）
        """
        key = os.path.normpath(os.path.abspath(path))
        if key in self._texts:
            return self._texts[key]
        text = doc_common.read_text(key)
        if text is None:
            self.read_findings.append((key, None, self.t(READ_MESSAGE), "warning"))
        self._texts[key] = text
        return text

    def rel(self, path):
        """求 path 相对项目根的 POSIX 路径，用作发现的 `file` 字段。

        参数：path —— 文件路径
        返回：str，相对项目根的 POSIX 路径；不在项目根下时回落到绝对路径，
              保证结果始终是可直接展示的字符串。
        """
        rel = doc_common.rel_posix(path, self.project_root)
        if rel is not None:
            return rel
        return doc_common.to_posix(os.path.abspath(path))

    def rel_docs(self, path):
        """求 path 相对文档根的 POSIX 路径。

        参数：path —— 文件路径
        返回：str（相对文档根、用 / 分隔），不在文档根下时返回 None。
        """
        return doc_common.rel_posix(path, self.docs_root)

    def md_files(self):
        """文档根下未排除的 .md 绝对路径清单（已排序，首次调用后缓存）。

        返回：list[str]，绝对路径。
        """
        if self._md_files is None:
            self._md_files = doc_common.iter_md_files(self.docs_root, self.config)
        return self._md_files


def _validate_config(config):
    """校验配置里的规则号：出现 RULES 没有的规则号就抛 ConfigError。

    级别取值（error / warning / off）已在 `doc_common.load_config` 里校验过。

    参数：config —— 完整配置字典
    抛出：doc_common.ConfigError —— 出现未知规则号，消息里带该规则号
    """
    language = doc_common.language_of(config)
    for rule_id in (config.get("rules") or {}):
        if rule_id not in RULES:
            raise doc_common.ConfigError(
                messages.t("lint.config.unknown_rule", language, id=rule_id))


def _active_rules(only, levels, language=doc_common.DEFAULT_LANGUAGE):
    """选出本次实际要跑的规则。

    规则号不认识（`only` 里有、RULES 里没有）时抛 ConfigError；配置级别为
    "off" 的规则被跳过；`only` 为 None 时取全部规则。返回顺序与 RULES 一致。

    参数：only   —— 规则号集合，None 表示全部规则
    参数：levels —— 配置里的规则级别表
    参数：language —— 消息语言，未知规则号的报错用它取词
    返回：list[Rule]
    抛出：doc_common.ConfigError —— only 里出现未知规则号
    """
    if only is not None:
        for rule_id in only:
            if rule_id not in RULES:
                raise doc_common.ConfigError(
                    messages.t("lint.config.unknown_only", language, id=rule_id))
    selected = []
    for rule in RULES.values():
        if only is not None and rule.id not in only:
            continue
        if levels.get(rule.id) == "off":
            continue
        selected.append(rule)
    return selected


def _level_for(rule, default_level, levels):
    """决定一条发现的级别：配置优先，没配时用规则给的默认级别。

    参数：rule          —— 产出该发现的 Rule
    参数：default_level —— 发现自带的默认级别
    参数：levels        —— 配置里的规则级别表
    返回：str，"error" 或 "warning"（"off" 的规则不会被跑到）。
    """
    configured = levels.get(rule.id)
    if configured in _ACTIVE_LEVELS:
        return configured
    return default_level


def _i01_enabled(only, levels):
    """单文件模式是否要加 I01 的未链接提醒。

    这条特例也算 I01 的一次发现：`only` 给了但不含 I01，或配置把 I01 配成
    off 时都不加。

    参数：only   —— 规则号集合，None 表示全部规则
    参数：levels —— 配置里的规则级别表
    返回：bool，需要加这条发现时为 True
    """
    if only is not None and "I01" not in only:
        return False
    return levels.get("I01") != "off"


def _make_finding(ctx, rule_id, line, message, level, path):
    """把规则的产出整理成统一的发现字典。

    参数：ctx     —— 检查上下文（用于求相对路径）
    参数：rule_id —— 规则号（项目级规则带自己的规则号，READ 用 "READ"）
    参数：line    —— 行号；None 表示整份文档 / 无法定位到行
    参数：message —— 中文说明
    参数：level   —— 最终级别（已按配置决定）
    参数：path    —— 发现所属文件的绝对路径
    返回：dict，键为 rule / level / file / line / message。
    """
    return {"rule": rule_id, "level": level, "file": ctx.rel(path),
            "line": line, "message": message}


def _collect(ctx, rules):
    """跑给定的规则并汇总全部发现（含 READ 伪规则的发现）。

    先跑 scope == "project" 的规则（每条只调一次），再对 `ctx.md_files()`
    里的每个文件跑 scope == "file" 的规则。

    参数：ctx   —— 检查上下文
    参数：rules —— 要跑的 Rule 列表（已排除 off 的规则）
    返回：list[Finding]，尚未排序、未做基线抑制。
    """
    findings = []
    for rule in rules:
        if rule.scope != "project":
            continue
        for path, line, message, default_level in rule.run(ctx):
            findings.append(_make_finding(ctx, rule.id, line, message,
                                          _level_for(rule, default_level, ctx.levels), path))
    for path in ctx.md_files():
        for rule in rules:
            if rule.scope != "file":
                continue
            for line, message, default_level in rule.run(ctx, path):
                findings.append(_make_finding(ctx, rule.id, line, message,
                                              _level_for(rule, default_level, ctx.levels), path))
    for path, line, message, level in ctx.read_findings:
        findings.append(_make_finding(ctx, READ_RULE_ID, line, message, level, path))
    return findings


def _baseline_path(project_root):
    """基线文件的绝对路径：`<项目根>/tools/doc_kit/lint_baseline.json`。

    参数：project_root —— 项目根目录
    返回：str，基线文件的绝对路径。
    """
    return os.path.join(os.path.abspath(project_root), *doc_common.BASELINE_FILE.split("/"))


def _load_baseline(project_root, language=doc_common.DEFAULT_LANGUAGE):
    """读取基线里的发现键集合。

    没有基线文件返回空集合；文件读不出、不是 JSON、或结构不对时，当作没有
    基线继续，并往 stderr 写一句含「基线」的提示。

    参数：project_root —— 项目根目录
    参数：language     —— 消息语言，提示信息用它取词
    返回：set[str]，基线里记录的发现键。
    """
    path = _baseline_path(project_root)
    if not os.path.exists(path):
        return set()
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
        data = json.loads(raw.decode("utf-8"))
    except (OSError, UnicodeDecodeError, ValueError) as exc:
        print(messages.t("lint.baseline.unreadable", language, path=path, error=exc),
              file=sys.stderr)
        return set()
    keys = data.get("keys") if isinstance(data, dict) else None
    if not isinstance(keys, list):
        print(messages.t("lint.baseline.bad_format", language, path=path), file=sys.stderr)
        return set()
    return {key for key in keys if isinstance(key, str)}


def _finish(ctx, findings, ignore_baseline):
    """排序、做基线抑制并统计，得到 `lint_project` / `lint_files` 的返回值。

    排序键是 (file, line or 0, rule)：没有行号的发现排在同一文件最前面。
    基线里的键对应的发现计入 suppressed，不放进 findings。

    参数：ctx             —— 检查上下文（提供项目根）
    参数：findings        —— `_collect` 得到的发现列表
    参数：ignore_baseline —— True 时不做基线抑制，全部照报
    返回：dict，键为 errors / warnings / suppressed / findings。
    """
    findings.sort(key=lambda finding: (finding["file"], finding["line"] or 0, finding["rule"]))
    suppressed = 0
    kept = findings
    if not ignore_baseline:
        baseline = _load_baseline(ctx.project_root, ctx.language)
        kept = []
        for finding in findings:
            if finding_key(finding) in baseline:
                suppressed += 1
            else:
                kept.append(finding)
    return {
        "errors": sum(1 for finding in kept if finding["level"] == "error"),
        "warnings": sum(1 for finding in kept if finding["level"] == "warning"),
        "suppressed": suppressed,
        "findings": kept,
    }


def lint_project(project_root, config=None, *, only=None, ignore_baseline=False):
    """全量检查：对文档根下每份未排除的 .md 跑全部规则。

    参数：project_root   —— 项目根目录
    参数：config         —— 完整配置；None 时用 `doc_common.load_config(project_root)`
    参数：only           —— 只跑这些规则号，None 表示全部；出现未知规则号抛 ConfigError
    参数：ignore_baseline —— True 时忽略基线，全部照报
    返回：dict，键为 errors / warnings / suppressed / findings。
    抛出：doc_common.ConfigError —— 配置或 only 里出现未知规则号
    """
    if config is None:
        config = doc_common.load_config(project_root)
    _validate_config(config)
    ctx = LintContext(project_root, config)
    rules = _active_rules(only, ctx.levels, ctx.language)
    return _finish(ctx, _collect(ctx, rules), ignore_baseline)


def lint_files(project_root, files, config=None, *, only=None, ignore_baseline=False):
    """单文件检查：只对给定的文档跑文件级规则。

    每个给定路径先做归一化（反斜杠换成正斜杠再转绝对路径），然后跳过：
    不是 .md 的、不存在的、在文档根下但被排除的、既不在文档根下也不是项目根
    `AGENTS.md` / `CLAUDE.md` 的（这一类会在 stderr 提示一句，避免静默跳过）。
    其余文件跑全部生效的文件级规则（是否适用由规则自己判断）；此外，文档根下
    不是入口 `index.md` 的文件若没有被任何别的文档链接到，按 I01 报一条没有
    行号的发现（设计 5.6 的单文件模式特例）。

    参数：project_root   —— 项目根目录
    参数：files          —— 待检查的路径列表（相对或绝对、任意分隔符）
    参数：config         —— 完整配置；None 时用 `doc_common.load_config(project_root)`
    参数：only           —— 只跑这些规则号，None 表示全部；出现未知规则号抛 ConfigError
    参数：ignore_baseline —— True 时忽略基线，全部照报
    返回：dict，键为 errors / warnings / suppressed / findings。
    抛出：doc_common.ConfigError —— 配置或 only 里出现未知规则号
    """
    if config is None:
        config = doc_common.load_config(project_root)
    _validate_config(config)
    ctx = LintContext(project_root, config)
    rules = [rule for rule in _active_rules(only, ctx.levels, ctx.language)
             if rule.scope == "file"]
    index_path = os.path.normpath(os.path.join(ctx.docs_root, "index.md"))
    findings = []
    for given in files:
        path = os.path.realpath(
            os.path.normpath(os.path.abspath(doc_common.to_posix(given))))
        if not path.endswith(".md"):
            continue
        if not os.path.isfile(path):
            continue
        rel_docs = ctx.rel_docs(path)
        if rel_docs is not None:
            if doc_common.is_excluded(rel_docs, config):
                continue
        elif ctx.rel(path) not in ("AGENTS.md", "CLAUDE.md"):
            # 显式 --file 给了文档根外的路径时不能静默跳过，否则用户会以为
            # 已经检查过。项目根的 AGENTS.md / CLAUDE.md 属于允许的例外。
            print(ctx.t("lint.cli.skip_outside", path=doc_common.to_posix(path)), file=sys.stderr)
            continue
        for rule in rules:
            for line, message, default_level in rule.run(ctx, path):
                findings.append(_make_finding(ctx, rule.id, line, message,
                                              _level_for(rule, default_level, ctx.levels), path))
        if (rel_docs is not None and path != index_path
                and _i01_enabled(only, ctx.levels)
                and not is_linked_by_any(ctx, path)):
            rule = RULES["I01"]
            findings.append(_make_finding(ctx, rule.id, None, ctx.t(_I01_MESSAGE),
                                          _level_for(rule, rule.default_level, ctx.levels), path))
    for path, line, message, level in ctx.read_findings:
        findings.append(_make_finding(ctx, READ_RULE_ID, line, message, level, path))
    return _finish(ctx, findings, ignore_baseline)


def finding_key(finding):
    """发现对应的基线键：`规则号|文件|消息`，不含行号。

    行号会随文档增删而变化，把它排除在外，基线才不会天天失效。

    参数：finding —— 发现字典
    返回：str，基线键。
    """
    return "%s|%s|%s" % (finding["rule"], finding["file"], finding["message"])


def write_baseline(project_root, config=None):
    """把当前全部发现（无视已有基线）的键写入 `tools/doc_kit/lint_baseline.json`。

    文件内容为 `{"version": 1, "keys": [按字典序排好的键, …]}`。这是全量检查
    的写文件入口，另一个显式写入口是 `init_config`。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置；None 时用 `doc_common.load_config(project_root)`
    返回：str，写好的基线文件绝对路径。
    抛出：doc_common.ConfigError —— 配置无效（沿用 load_config / lint_project 的校验）
    """
    result = lint_project(project_root, config, ignore_baseline=True)
    keys = sorted({finding_key(finding) for finding in result["findings"]})
    path = _baseline_path(project_root)
    parent = os.path.dirname(path)
    if parent and not os.path.isdir(parent):
        os.makedirs(parent)
    with open(path, "w", encoding="utf-8", newline="\n") as fh:
        json.dump({"version": 1, "keys": keys}, fh, ensure_ascii=False, indent=2)
        fh.write("\n")
    return path


def staged_docs(project_root, config=None, language=doc_common.DEFAULT_LANGUAGE):
    """列出 git 已暂存的文档，返回绝对路径；项目不在 git 仓库里返回 None。

    先跑 `git rev-parse --is-inside-work-tree` 判断项目是否在 git 工作树里，
    不是就返回 None（调用方据此报「不在 git 仓库」）。再用
    `git diff --cached --name-only -z` 取已暂存的路径：`-z` 用 NUL 分隔，
    所以按 NUL 拆分而不是按行拆，路径里带空格或换行也不会被切错。git 输出的
    路径相对仓库根（项目根可能是仓库里的子目录），因此先用
    `git rev-parse --show-toplevel` 取仓库根再拼绝对路径。最后只保留文档根下、
    存在、`.md` 结尾的文件：不存在的（例如已暂存的删除）与不落在文档根下的
    在这里直接过滤掉，被排除项排除的文件仍留给 `lint_files` 处理。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置；None 时用 `doc_common.load_config(project_root)`
                          （只用来定位文档根）
    参数：language     —— 异常消息的语言
    返回：list[str] | None，已暂存文档的绝对路径（已 normpath、按 git 的输出
          顺序）；项目不在 git 仓库里时为 None
    抛出：GitCommandError —— git 不在 PATH 上，或 rev-parse / diff 命令失败
          （「不是在仓库里」与「git 本身出错」靠 stderr 区分：前者返回 None，
          后者抛异常并把 stderr 原因带进消息）
    """
    project_root = os.path.abspath(project_root)
    code, out, err = git_output(project_root, "rev-parse", "--is-inside-work-tree")
    if code == 127:   # git 不在 PATH 上，与「不是仓库」区分开
        raise GitCommandError(messages.t("lint.git.unavailable", language))
    if code != 0:
        if "not a git repository" in err.lower():
            return None
        raise GitCommandError(messages.t("lint.git.inside_failed", language,
                                         code=code, error=err.strip()))
    if out.strip() != "true":
        return None
    code, out, err = git_output(project_root, "rev-parse", "--show-toplevel")
    if code != 0:
        raise GitCommandError(messages.t("lint.git.toplevel_failed", language,
                                         code=code, error=err.strip()))
    if not out.strip():
        raise GitCommandError(messages.t("lint.git.toplevel_empty", language))
    repo_root = os.path.realpath(os.path.abspath(out.strip()))
    code, out, err = git_output(project_root, "diff", "--cached", "--name-only", "-z")
    if code != 0:
        raise GitCommandError(messages.t("lint.git.diff_failed", language,
                                         code=code, error=err.strip()))
    if config is None:
        config = doc_common.load_config(project_root)
    docs_root = os.path.realpath(doc_common.docs_root(project_root, config))
    found = []
    for rel in out.split("\x00"):
        if not rel or not rel.endswith(".md"):
            continue
        path = os.path.normpath(os.path.join(repo_root, rel))
        if not os.path.isfile(path):
            continue
        if doc_common.rel_posix(path, docs_root) is None:
            continue
        found.append(path)
    return found


def init_config(project_root, config_file=None):
    """把默认配置写到配置文件路径，返回写好的绝对路径。

    目标路径的规则与 `doc_common.load_config` 一致：给了 config_file 就用它
    （相对路径按项目根解释），否则用 `<项目根>/tools/doc_kit/config.json`。
    父目录不存在时自动创建。文件已存在时抛 `FileExistsError`，**不覆盖**已有
    配置——这是本脚本除 `--write-baseline` 外唯一的写文件入口。

    参数：project_root —— 项目根目录
    参数：config_file  —— 目标配置文件路径（相对项目根或绝对路径），None 用默认路径
    返回：str，写好的配置文件绝对路径
    抛出：FileExistsError —— 目标文件已经存在
    抛出：OSError         —— 目录建不出来或文件写不进去
    """
    project_root = os.path.abspath(project_root)
    if config_file is not None:
        path = config_file
        if not os.path.isabs(path):
            path = os.path.join(project_root, path)
    else:
        path = os.path.join(project_root, *doc_common.CONFIG_FILE.split("/"))
    path = os.path.abspath(path)
    if os.path.exists(path):
        raise FileExistsError(path)
    parent = os.path.dirname(path)
    if parent and not os.path.isdir(parent):
        os.makedirs(parent)
    with open(path, "w", encoding="utf-8", newline="\n") as fh:
        json.dump(doc_common.default_config(), fh, ensure_ascii=False, indent=2)
        fh.write("\n")
    return path


def format_text(result, quiet_warnings=False, language=doc_common.DEFAULT_LANGUAGE):
    """把检查结果排成人读的文本。

    每条发现一行：`文件:行: [规则号 级别] 说明`；没有行号的写成
    `文件: [规则号 级别] 说明`。最后一行是汇总。`quiet_warnings=True` 时
    不列 warning 的行，但汇总里仍照常计数。

    参数：result         —— `lint_project` / `lint_files` 的返回值
    参数：quiet_warnings —— True 时文本里不列 warning 行
    参数：language       —— 汇总行的语言
    返回：str，多行文本（不含结尾换行）。
    """
    lines = []
    for finding in result["findings"]:
        if quiet_warnings and finding["level"] == "warning":
            continue
        if finding["line"] is None:
            location = finding["file"]
        else:
            location = "%s:%d" % (finding["file"], finding["line"])
        lines.append("%s: [%s %s] %s"
                     % (location, finding["rule"], finding["level"], finding["message"]))
    lines.append(messages.t("lint.report.summary", language,
                            errors=result["errors"], warnings=result["warnings"],
                            suppressed=result["suppressed"]))
    return "\n".join(lines)


def _run_init_config(argv):
    """`init-config` 子命令的入口：解析参数并写出默认配置。

    参数：argv —— 子命令之后的参数列表（不含 "init-config" 本身）
    返回：int，退出码 0（写出成功）/ 1（写文件失败）/ 2（用法错误、文件已存在）
    """
    parser = argparse.ArgumentParser(
        prog="doc_lint.py init-config",
        description=messages.t("lint.cli.init_description", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--root", default=".",
                        help=messages.t("lint.cli.root_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--config", default=None,
                        help=messages.t("lint.cli.target_config_help", doc_common.DEFAULT_LANGUAGE))
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:  # argparse 的用法错误与 --help 都走 SystemExit
        return 0 if exc.code == 0 else 2
    try:
        path = init_config(args.root, args.config)
    except FileExistsError as exc:
        print(messages.t("lint.cli.init_exists", doc_common.DEFAULT_LANGUAGE, path=exc),
              file=sys.stderr)
        return 2
    except OSError as exc:
        print(messages.t("lint.cli.init_failed", doc_common.DEFAULT_LANGUAGE, error=exc),
              file=sys.stderr)
        return 1
    print(path)
    return 0


def main(argv=None):
    """命令行入口。

    先识别子命令：第一个参数是 `init-config` 时交给 `_run_init_config`，其余
    情况按检查选项解析。`--file` 与 `--staged` 互斥，同时给出由 argparse 报
    用法错误（退出码 2）。`--file` 与 `--staged` 都走 `lint_files` 的单文件
    模式；`--staged` 在项目不在 git 仓库里时按用法错误处理。

    参数：argv —— 参数列表（不含程序名）；None 时用 `sys.argv[1:]`
    返回：int，退出码 0 / 1 / 2，含义见模块 docstring。
    """
    doc_common.reconfigure_stdio()
    if argv is None:
        argv = sys.argv[1:]
    argv = list(argv)
    if argv and argv[0] == "init-config":
        return _run_init_config(argv[1:])
    parser = argparse.ArgumentParser(
        prog="doc_lint.py",
        description=messages.t("lint.cli.description", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--root", default=".",
                        help=messages.t("lint.cli.root_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--config", default=None,
                        help=messages.t("lint.cli.config_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--json", action="store_true", dest="as_json",
                        help=messages.t("lint.cli.json_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--only", default=None,
                        help=messages.t("lint.cli.only_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--strict", action="store_true",
                        help=messages.t("lint.cli.strict_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--quiet-warnings", action="store_true",
                        help=messages.t("lint.cli.quiet_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--ignore-baseline", action="store_true",
                        help=messages.t("lint.cli.ignore_baseline_help",
                                        doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--write-baseline", action="store_true",
                        help=messages.t("lint.cli.write_baseline_help",
                                doc_common.DEFAULT_LANGUAGE))
    target = parser.add_mutually_exclusive_group()
    target.add_argument("--file", action="append", nargs="+", dest="files", metavar="PATH",
                        help=messages.t("lint.cli.file_help", doc_common.DEFAULT_LANGUAGE))
    target.add_argument("--staged", action="store_true",
                        help=messages.t("lint.cli.staged_help", doc_common.DEFAULT_LANGUAGE))
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:  # argparse 的用法错误与 --help 都走 SystemExit
        return 0 if exc.code == 0 else 2

    only = None
    if args.only is not None:
        only = {part.strip() for part in args.only.split(",") if part.strip()}
    try:
        config = doc_common.load_config(args.root, args.config)
        language = doc_common.language_of(config)
        if args.write_baseline:
            try:
                print(write_baseline(args.root, config))
            except OSError as exc:   # 目录不可写等：给出提示而不是 traceback
                print(messages.t("lint.cli.baseline_failed", language, error=exc),
                      file=sys.stderr)
                return 2
            return 0
        if args.staged:
            staged = staged_docs(args.root, config, language)
            if staged is None:
                print(messages.t("lint.cli.not_git", language), file=sys.stderr)
                return 2
            result = lint_files(args.root, staged, config, only=only,
                                ignore_baseline=args.ignore_baseline)
        elif args.files is not None:
            given = [path for group in args.files for path in group]
            result = lint_files(args.root, given, config, only=only,
                                ignore_baseline=args.ignore_baseline)
        else:
            result = lint_project(args.root, config, only=only,
                                  ignore_baseline=args.ignore_baseline)
    except doc_common.ConfigError as exc:
        print(str(exc), file=sys.stderr)
        return 2
    except GitCommandError as exc:
        print(messages.t("lint.cli.git_list_failed", language, error=exc), file=sys.stderr)
        return 2

    if args.as_json:
        print(json.dumps(result, ensure_ascii=False, indent=2))
    else:
        print(format_text(result, quiet_warnings=args.quiet_warnings, language=language))
    if result["errors"] > 0:
        return 1
    if args.strict and result["warnings"] > 0:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
