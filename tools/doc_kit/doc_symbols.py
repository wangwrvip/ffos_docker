"""doc-kit 符号存在性检查：按外置 JSON 规则表核对文档声明的符号在源文件里是否存在。

职责：
- `load_rules` 读取规则文件并做完整校验（顶层结构、每组的 `doc` / `symbols`、
  每条符号的 `name` / `type` / `file`、类型是否认识、`regex` 的 `pattern`、
  `field` / `field_func` 的 `Struct.field` 写法）；
- `read_source` 按 UTF-8（含 BOM）→ GBK 的顺序解码源文件；都失败按读不出处理；
- `check` 逐组、逐条检查符号，产出统一的 Result 字典；
- `format_report` 生成人读报告；`main` 是命令行入口。

实现了设计 5.7 表的全部类型：`file`、`class`、`struct`、`function`、`field`、
`field_func`、`variable`、`macro`、`enum`、`regex`、`example`。

用法：

    python3 tools/doc_kit/doc_symbols.py [--root DIR] [--rules FILE]
                                         [--json-out FILE] [--quiet]

默认规则表是 `<项目根>/tools/doc_kit/doc_symbols.json`。脚本只读，唯一的写
文件入口是显式给出的 `--json-out`。

退出码：
- 0：全部 PASS / SKIP（规则表为空也是 0）；
- 1：有 FAIL，或规则文件本身有问题（原因写到 stderr）；
- 2：用法错误，或 `--json-out` 指定的文件写不进去。
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys
import tempfile

# 以脚本方式运行时禁止写 .pyc：安装到目标项目后，任何运行方式都不应新增文件
# （全局约束只允许显式的 --json-out 写文件）。必须在 `import doc_common` 之前
# 设置，否则 doc_common 的字节码缓存已经落盘；`__main__` 守卫避免影响测试进程。
if __name__ == "__main__":
    sys.dont_write_bytecode = True

import doc_common
from messages import t

# 规则文件相对项目根的默认位置（与 doc_common.CONFIG_FILE 同一套约定）。
DEFAULT_RULES_FILE = "tools/doc_kit/doc_symbols.json"

# 结果状态：通过 / 失败 / 跳过。
PASS = "PASS"
FAIL = "FAIL"
SKIP = "SKIP"

# 源文件解码顺序：先 UTF-8（utf-8-sig 顺带去掉 BOM），再 GBK；都失败按读不出
# 处理，不用 Latin-1 兜底，避免把未知编码解成乱码后给出误导性结果。
_SOURCE_ENCODINGS = ("utf-8-sig", "gbk")

# example 类型不检查，直接计 SKIP。
_EXAMPLE_TYPE = "example"

# field / field_func 向上查找所属结构体、typedef 形式向下确认结构体名的最大
# 行数，沿用参考脚本的取值（字段所在行本身也算在扫描范围内）。
_FIELD_UP_LINES = 150
_FIELD_DOWN_LINES = 200

# 一条检查结果：{"doc": str, "name": str, "type": str, "file": str,
# "status": "PASS" / "FAIL" / "SKIP", "location": str, "message": str}。
# PASS 时 location 是「文件:行号」（file 类型是文件路径本身）；FAIL / SKIP
# 时 location 是空串，原因写在 message 里。
Result = dict

# 已实现类型的说明文字：用于失败消息「源文件里没有找到<说明>」和通过消息。
_TYPE_KEYS = {
    "file": "symbols.type.file",
    "class": "symbols.type.class",
    "struct": "symbols.type.struct",
    "function": "symbols.type.function",
    "field": "symbols.type.field",
    "field_func": "symbols.type.field_func",
    "variable": "symbols.type.variable",
    "macro": "symbols.type.macro",
    "enum": "symbols.type.enum",
    "regex": "symbols.type.regex",
}
# 中文兼容映射：外部若按旧名字取说明文字，行为不变。
TYPE_LABELS = {type_: t(key, "zh") for type_, key in _TYPE_KEYS.items()}


def _type_label(type_, language):
    """取某个符号类型在该语言下的说明文字。

    参数：type_    —— 符号类型（_TYPE_KEYS 的键）
    参数：language —— 语言代码
    返回：str，如「结构体」/ "struct"
    """
    return t(_TYPE_KEYS[type_], language)

# 规则表允许的全部类型：TYPE_LABELS 的键（需要检查源文件的类型）加上 example
# （不检查源文件、只计 SKIP）。规则表里出现其它类型一律视为规则错误。
_KNOWN_TYPES = frozenset(TYPE_LABELS) | {_EXAMPLE_TYPE}


class RuleError(Exception):
    """规则文件本身有问题：读不出、不是 JSON、结构不对、缺字段、未知类型等。

    调用方（`main`）捕获后把消息写到 stderr，并以退出码 1 结束；
    库函数不要把这类错误吞掉，也不要在检查中途悄悄跳过一条坏规则。
    """


def _source_path(project_root, rel):
    """把规则里相对项目根的源文件路径解析成绝对路径。

    `rel` 先归一化成正斜杠；绝对路径原样使用，相对路径按项目根拼接。

    参数：project_root —— 项目根目录
    参数：rel          —— 规则里的 `file` 字段（相对项目根）
    返回：str，源文件的绝对路径
    """
    norm = doc_common.to_posix(rel)
    if os.path.isabs(norm):
        return os.path.normpath(norm)
    return os.path.join(os.path.abspath(project_root), *norm.split("/"))


def read_source(project_root, rel):
    """读源文件内容，按 UTF-8（含 BOM）→ GBK 依次尝试解码。

    换行统一成 LF，保证行号与正则匹配不受 CRLF 影响。文件不存在、不是普通
    文件、读取失败或两种编码都解不出时返回 None，不抛异常；不再用 Latin-1
    兜底，避免把未知编码的文件解成乱码后给出误导性的符号结果。调用方
    （`_check_symbol`）会再用 `os.path.exists` 区分「不存在（文件已移动？）」
    与「存在但读不出」，两种情况给出不同的失败消息。

    参数：project_root —— 项目根目录
    参数：rel          —— 规则里的 `file` 字段（相对项目根）
    返回：str（换行已统一为 \\n）或 None（读不出）
    """
    path = _source_path(project_root, rel)
    # 规则表来自项目自己，但越界路径不应被读取：只读检查也不应越过项目根。
    if doc_common.rel_posix(os.path.realpath(path),
                            os.path.realpath(project_root)) is None:
        return None
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except OSError:
        return None
    text = None
    for encoding in _SOURCE_ENCODINGS:
        try:
            text = raw.decode(encoding)
            break
        except UnicodeDecodeError:
            continue
    if text is None:  # 两种编码都失败：返回 None，由调用方报「读不出」
        return None
    return text.replace("\r\n", "\n").replace("\r", "\n")


def _group_parts(group, where, language=doc_common.DEFAULT_LANGUAGE):
    """校验一个规则组的结构，返回它的 doc 与 symbols。

    要求组是 JSON 对象、`doc` 是字符串、`symbols` 是列表；组内每条符号的字段
    与类型由 `_validate_symbol` 校验。

    参数：group —— 规则组（`{"doc": …, "symbols": [...]}`）
    参数：where —— 出错消息里的定位说明（如「规则表第 1 组」）
    返回：tuple，`(doc, symbols)`
    抛出：RuleError —— 结构不合法
    """
    if not isinstance(group, dict):
        raise RuleError(t("symbols.rule.not_object", language, where=where))
    doc = group.get("doc")
    symbols = group.get("symbols")
    if not isinstance(doc, str):
        raise RuleError(t("symbols.rule.missing_doc", language, where=where))
    if not isinstance(symbols, list):
        raise RuleError(t("symbols.rule.bad_symbols", language, where=where))
    return doc, symbols


def _validate_symbol(symbol, index, language=doc_common.DEFAULT_LANGUAGE):
    """校验一条符号规则；不合法时抛 RuleError，消息里带摊平后的序号。

    `index` 是把所有组的 symbols 按规则表顺序摊开后从 1 数起的序号。校验项：
    符号是 JSON 对象、`name` / `type` 是非空字符串、类型在已知集合内、
    `regex` 有字符串 `pattern`、`field` / `field_func` 的 `name` 写成
    `Struct.field` 且两段都非空、除 `example` 外有非空字符串 `file`。

    参数：symbol —— 符号规则
    参数：index  —— 摊平后的符号序号（从 1 起）
    返回：无返回值
    抛出：RuleError —— 符号规则不合法
    """
    if not isinstance(symbol, dict):
        raise RuleError(t("symbols.rule.symbol_not_object", language, index=index))
    name = symbol.get("name")
    shown = name if isinstance(name, str) and name else "?"
    where = t("symbols.rule.symbol_where", language, index=index, name=shown)
    if not isinstance(name, str) or not name:
        raise RuleError(t("symbols.rule.missing_name", language, where=where))
    type_ = symbol.get("type")
    if not isinstance(type_, str) or not type_:
        raise RuleError(t("symbols.rule.missing_type", language, where=where))
    if type_ not in _KNOWN_TYPES:
        raise RuleError(t("symbols.rule.unknown_type", language, where=where, type=type_))
    if type_ == "regex" and not isinstance(symbol.get("pattern"), str):
        raise RuleError(t("symbols.rule.regex_missing_pattern", language, where=where))
    if type_ in ("field", "field_func"):
        # 只检查 name 里有没有 "." 会让「Dev_t.」这种只有结构体名的写法通过校验，
        # 随后字段正则退化成匹配任意以 ; / [ 结尾的行，造成假 PASS。
        struct_part, _sep, field_part = name.partition(".")
        if not struct_part or not field_part:
            raise RuleError(t("symbols.rule.bad_field_name", language,
                               where=where, type=type_))
    file_value = symbol.get("file")
    if isinstance(file_value, str) and file_value:
        return
    if type_ == _EXAMPLE_TYPE:   # example 不检查源文件，可以不写 file
        return
    raise RuleError(t("symbols.rule.missing_file", language, where=where))


def load_rules(path, language=doc_common.DEFAULT_LANGUAGE):
    """读取规则文件，做完整校验，返回其中的 `rules` 数组。

    容忍 UTF-8 BOM。校验项：文件可读且是合法 JSON、顶层是对象、`rules` 是
    列表；每组有字符串 `doc` 与列表 `symbols`；每条符号有非空字符串
    `name` / `type`、类型在 `_KNOWN_TYPES` 内、`regex` 有字符串 `pattern`、
    `field` / `field_func` 的 `name` 写成 `Struct.field` 且两段都非空、除
    `example` 外有非空字符串 `file`。规则文件以 `{"rules": []}` 表示空规则表，
    返回空列表。

    出错消息固定如下，N 都从 1 数：组级问题为「规则表第 N 组：<问题>」；
    符号级问题为「规则表第 N 个符号（<name>）：<问题>」，N 是把所有组的
    符号按规则表顺序摊开后的序号。

    参数：path —— 规则文件的路径
    返回：list，规则组列表
    抛出：RuleError —— 文件读不出、不是 JSON、结构不对、符号规则不合法
    """
    if not os.path.isfile(path):
        raise RuleError(t("symbols.rule.file_missing", language, path=path))
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except OSError as exc:
        raise RuleError(t("symbols.rule.file_unreadable", language, path=path, error=exc))
    try:
        text = raw.decode("utf-8-sig")
    except UnicodeDecodeError as exc:
        raise RuleError(t("symbols.rule.file_not_utf8", language, path=path, error=exc))
    try:
        data = json.loads(text)
    except ValueError as exc:
        raise RuleError(t("symbols.rule.file_bad_json", language, path=path, error=exc))
    if not isinstance(data, dict):
        raise RuleError(t("symbols.rule.file_top_level", language, path=path))
    rules = data.get("rules")
    if not isinstance(rules, list):
        raise RuleError(t("symbols.rule.file_rules_not_list", language, path=path))
    symbol_index = 0  # 摊平后的符号序号，跨组连续计数
    for group_index, group in enumerate(rules, 1):
        _doc, symbols = _group_parts(
            group, t("symbols.rule.group_where", language, index=group_index), language)
        for symbol in symbols:
            symbol_index += 1
            _validate_symbol(symbol, symbol_index, language)
    return rules


def _line_of(content, match):
    """求正则匹配在内容里的行号（从 1 起）。

    参数：content —— 全文（换行已统一为 \\n）
    参数：match   —— `re.Match` 对象
    返回：int，匹配起点所在的行号
    """
    return content.count("\n", 0, match.start()) + 1


def _class_line(content, name):
    """在源文件里找类定义，返回所在行号；找不到返回 None。

    普通类用 `\\bclass\\s+Name\\b`。`Outer::Inner` 形式要求外层与内层两个
    类名都出现，返回内层类所在的行号（原脚本只报外层名字，这里更精确）。
    名字先 `re.escape`，`operator==` 这类含正则元字符的名字按字面匹配。

    参数：content —— 源文件全文
    参数：name    —— 规则里的符号名（普通类名或 `Outer::Inner`）
    返回：int | None，类定义所在行号
    """
    if "::" in name:
        outer, inner = name.split("::", 1)
        if re.search(r"\bclass\s+%s\b" % re.escape(outer), content) is None:
            return None
        match = re.search(r"\bclass\s+%s\b" % re.escape(inner), content)
        if match is None:
            return None
        return _line_of(content, match)
    match = re.search(r"\bclass\s+%s\b" % re.escape(name), content)
    return None if match is None else _line_of(content, match)


def _struct_line(content, name):
    """在源文件里找结构体定义，返回所在行号；找不到返回 None。

    三种写法都算存在：`}\\s*Name\\s*;`（typedef 形式）、
    `\\bstruct\\s+Name\\s*\\{`（具名结构体），以及名字后跟 `final` 和 / 或基类
    列表再 `{` 的 C++ 写法（`struct Foo : Base {`、`struct Bar final {`、
    `struct Baz final : Base {`）。先查 typedef 形式，与参考脚本一致。
    名字先 `re.escape`。

    参数：content —— 源文件全文
    参数：name    —— 结构体名
    返回：int | None，结构体定义所在行号
    """
    escaped = re.escape(name)
    match = re.search(r"\}\s*%s\s*;" % escaped, content)
    if match is None:
        match = re.search(
            r"\bstruct\s+%s\s*(?:final\s*)?(?::[^{;]*)?\{" % escaped, content)
    return None if match is None else _line_of(content, match)


def _function_line(content, name):
    """在源文件里找函数，返回所在行号；找不到返回 None。

    用 `\\bName\\s*\\(` 宽松匹配：声明、定义、调用点都算。名字先 `re.escape`。

    参数：content —— 源文件全文
    参数：name    —— 函数名
    返回：int | None，函数名所在行号
    """
    match = re.search(r"\b%s\s*\(" % re.escape(name), content)
    return None if match is None else _line_of(content, match)


def _macro_line(content, name):
    """在源文件里找宏定义，返回所在行号；找不到返回 None。

    用 `#\\s*define\\s+Name\\b`，`#` 与 `define` 之间允许空白（如 `#  define`）；
    结尾的 `\\b` 保证 `MAX` 不会匹配到 `MAX_DEV`。名字先 `re.escape`。

    参数：content —— 源文件全文
    参数：name    —— 宏名
    返回：int | None，宏定义所在行号
    """
    match = re.search(r"#\s*define\s+%s\b" % re.escape(name), content)
    return None if match is None else _line_of(content, match)


def _enum_line(content, name):
    """在源文件里找枚举定义，返回所在行号；找不到返回 None。

    用 `\\benum\\s+(?:class\\s+|struct\\s+)?Name\\b`：C 的 `enum Name {` 与
    C++11 的 `enum class Name {` / `enum struct Name {` 都算存在；枚举成员本身
    不算枚举存在。名字先 `re.escape`。

    参数：content —— 源文件全文
    参数：name    —— 枚举名
    返回：int | None，枚举定义所在行号
    """
    match = re.search(r"\benum\s+(?:class\s+|struct\s+)?%s\b" % re.escape(name), content)
    return None if match is None else _line_of(content, match)


def _field_line(content, symbol, is_func_ptr):
    """在源文件里找结构体字段，返回字段所在行号；找不到返回 None。

    这是参考脚本 `check_field_exists` 的移植。符号名写成 `Struct.field`：先按
    字段形逐行找（`field` 只找普通字段 `\\bname\\s*[;\\[]`，`field_func` 只找
    函数指针 `\\(\\s*\\*\\s*name\\s*\\)`，两种互斥）；找到后从**字段所在行**
    向上最多 `_FIELD_UP_LINES` 行确认所属的 `typedef struct` / `class Name` /
    `struct Name {`。`class` / `struct` 形式确认到所属结构体即可通过；`typedef`
    形式还要从**字段所在行**向下最多 `_FIELD_DOWN_LINES` 行找到
    `}\\s*Struct\\s*;`——若结构体在字段上方就已闭合，这里找不到，从而避免把
    别的结构体里的同名字段误判成该结构体的字段。

    name 不写成 `Struct.field` 形式、或两段有一段为空时返回 None
    （`load_rules` 会先报规则错误）。名字先 `re.escape`，正则元字符按字面匹配。

    参数：content     —— 源文件全文（换行已统一为 \\n）
    参数：symbol      —— 符号规则（需要 `name`）
    参数：is_func_ptr —— True 时只认函数指针字段（field_func），否则只认普通字段
    返回：int | None，字段所在行号
    """
    name = symbol["name"]
    struct_name, _sep, field_name = name.partition(".")
    if not struct_name or not field_name:
        # 两段都要有内容；否则字段正则退化（空字段名会匹配任意 ; / [ 行），
        # 在未经 load_rules 校验的调用里造成假 PASS。
        return None
    if is_func_ptr:
        field_pattern = r"\(\s*\*\s*%s\s*\)" % re.escape(field_name)
    else:
        field_pattern = r"\b%s\s*[;\[]" % re.escape(field_name)

    lines = content.split("\n")
    for i, line in enumerate(lines):
        if re.search(field_pattern, line) is None:
            continue
        # 1. 向上找这段字段所属的结构体起点（含字段所在行）。
        struct_start = -1
        struct_kind = None
        for j in range(i, max(-1, i - _FIELD_UP_LINES), -1):
            prev_line = lines[j]
            if re.search(r"\btypedef\s+struct\b", prev_line):
                struct_start = j
                struct_kind = "typedef"
                break
            if re.search(r"\bclass\s+%s\b" % re.escape(struct_name), prev_line):
                struct_start = j
                struct_kind = "class"
                break
            if re.search(r"\bstruct\s+%s\s*\{" % re.escape(struct_name), prev_line):
                struct_start = j
                struct_kind = "struct"
                break
        if struct_start < 0:
            continue
        # 2. class / struct Name { ... } 形式：字段在结构体内即可。
        if struct_kind in ("class", "struct"):
            return i + 1
        # 3. typedef 形式：从字段所在行向下确认 `} Struct;`，字段上方已闭合的不算。
        close_pattern = r"\}\s*%s\s*;" % re.escape(struct_name)
        for k in range(i, min(len(lines), i + _FIELD_DOWN_LINES)):
            if re.search(close_pattern, lines[k]):
                return i + 1
    return None


def _variable_line(content, name):
    """在源文件里找变量，返回首次出现位置的行号；找不到返回 None。

    四种写法都算存在：`\\bextern\\s+…\\bName\\b`（extern 声明，必须在同一行；
    名字两侧的 `\\b` 保证 `extern char extbuf[16];` 不会替 `buf` 通过）、
    `\\bName\\s*[;=\\[]`（普通定义与数组定义）、`\\bName\\s*:\\s*[^:;]`
    （位域声明；`[^:;]` 同时排除了 `Name::member` 这种作用域写法）。
    名字先 `re.escape`，正则元字符按字面匹配。

    参数：content —— 源文件全文（换行已统一为 \\n）
    参数：name    —— 变量名
    返回：int | None，变量名所在行号
    """
    escaped = re.escape(name)
    for pattern in (r"\bextern\s+.*\b%s\b" % escaped,
                    r"\b%s\s*[;=\[]" % escaped,
                    r"\b%s\s*:\s*[^:;]" % escaped):
        match = re.search(pattern, content)
        if match is not None:
            return _line_of(content, match)
    return None


def _regex_line(content, symbol, language=doc_common.DEFAULT_LANGUAGE):
    """用规则里的 `pattern` 在源文件里搜索，返回首次匹配的行号；无匹配返回 None。

    `pattern` 按正则使用（不转义，这是 regex 类型的设计意图）；缺失、不是
    字符串或正则非法时抛 RuleError。

    参数：content —— 源文件全文
    参数：symbol  —— 符号规则（需要 `name` 与 `pattern`）
    返回：int | None，首次匹配所在行号
    抛出：RuleError —— 缺少 pattern 或 pattern 不是合法正则
    """
    name = symbol["name"]
    pattern = symbol.get("pattern")
    if not isinstance(pattern, str):
        raise RuleError(t("symbols.check.missing_pattern", language, name=name))
    try:
        match = re.search(pattern, content)
    except re.error as exc:
        raise RuleError(t("symbols.check.bad_pattern", language, name=name, error=exc))
    return None if match is None else _line_of(content, match)


# 类型 -> 匹配函数；只收「函数签名统一为 (content, name)」的类型。`regex`
# 需要整条规则（要读 pattern），`field` / `field_func` 需要额外参数，三者在
# `_check_symbol` 里单独分派。
_MATCHERS = {
    "class": _class_line,
    "struct": _struct_line,
    "function": _function_line,
    "macro": _macro_line,
    "enum": _enum_line,
    "variable": _variable_line,
}


def _check_symbol(project_root, doc, symbol, cache, language=doc_common.DEFAULT_LANGUAGE):
    """检查一条符号规则，返回一个 Result 字典。

    `file` 类型只看路径是否存在；`example` 直接记 SKIP；其余类型先读源文件
    （按绝对路径缓存），再用对应的匹配函数找符号。源文件不存在时的失败消息里
    含「文件已移动？」；源文件存在但读不出时单独说明；源文件里找不到符号时，
    失败消息带上源文件的相对路径，便于在长报告里直接定位。

    参数：project_root —— 项目根目录
    参数：doc          —— 这条规则所属的文档（原样进 Result）
    参数：symbol       —— 符号规则字典
    参数：cache        —— {源文件绝对路径: 内容或 None}，跨调用复用
    返回：dict，键为 doc / name / type / file / status / location / message
    抛出：RuleError —— 符号规则缺字段、类型未知、regex 的 pattern 非法
    """
    if not isinstance(symbol, dict):
        raise RuleError(t("symbols.check.doc_symbol_not_object", language,
                               doc=doc, symbol=symbol))
    name = symbol.get("name")
    type_ = symbol.get("type")
    if not isinstance(name, str) or not name:
        raise RuleError(t("symbols.check.doc_symbol_missing_name", language,
                               doc=doc, symbol=symbol))
    if not isinstance(type_, str) or not type_:
        raise RuleError(t("symbols.check.doc_symbol_missing_type", language,
                               doc=doc, name=name))
    file_value = symbol.get("file")
    if isinstance(file_value, str) and file_value:
        file_rel = doc_common.to_posix(file_value)
    elif type_ == _EXAMPLE_TYPE:   # 示例条目不检查源文件，可以不写 file
        file_rel = ""
    else:
        raise RuleError(t("symbols.check.doc_symbol_missing_file", language,
                               doc=doc, name=name))

    result = {"doc": doc, "name": name, "type": type_, "file": file_rel,
              "status": FAIL, "location": "", "message": ""}

    if type_ == _EXAMPLE_TYPE:
        result.update(status=SKIP, message=t("symbols.result.example", language))
        return result

    if type_ not in TYPE_LABELS:
        # 规则表未经 load_rules 校验时兜底：未知类型直接报规则错误。
        raise RuleError(t("symbols.check.doc_symbol_unknown_type", language,
                               doc=doc, name=name, type=type_))

    source_path = _source_path(project_root, file_rel)
    # 源文件必须落在项目根内；越界时给出规则错误，而不是读取项目外文件。
    if doc_common.rel_posix(os.path.realpath(source_path),
                            os.path.realpath(project_root)) is None:
        result["message"] = t("symbols.check.source_outside", language, file=file_rel)
        return result

    if type_ == "file":
        if os.path.exists(source_path):
            result.update(status=PASS, location=file_rel,
                          message=t("symbols.result.file_exists", language))
        else:
            result["message"] = t("symbols.result.file_missing", language, file=file_rel)
        return result

    if source_path not in cache:
        cache[source_path] = read_source(project_root, file_rel)
    content = cache[source_path]
    if content is None:
        if os.path.exists(source_path):
            result["message"] = t("symbols.result.source_unreadable", language, file=file_rel)
        else:
            result["message"] = t("symbols.result.source_missing", language, file=file_rel)
        return result

    if type_ == "regex":
        line = _regex_line(content, symbol, language)
    elif type_ == "field":
        line = _field_line(content, symbol, is_func_ptr=False)
    elif type_ == "field_func":
        line = _field_line(content, symbol, is_func_ptr=True)
    elif type_ in _MATCHERS:
        line = _MATCHERS[type_](content, name)
    else:  # 防御：TYPE_LABELS 里有、但没有匹配函数的类型
        raise RuleError(t("symbols.check.doc_symbol_unknown_type", language,
                               doc=doc, name=name, type=type_))

    if line is None:
        result["message"] = t("symbols.result.not_found", language,
                               label=_type_label(type_, language), name=name, file=file_rel)
    else:
        result.update(status=PASS, location="%s:%d" % (file_rel, line),
                      message=t("symbols.result.found", language,
                                     label=_type_label(type_, language)))
    return result


def check(project_root, rules, cache=None, language=doc_common.DEFAULT_LANGUAGE):
    """按规则组逐条检查符号，返回结果列表。

    `rules` 是 `load_rules` 的输出：规则组的列表，每组形如
    `{"doc": …, "symbols": [...]}`。结果顺序与规则表一致（组内按符号顺序）。
    源文件内容按绝对路径缓存在 `cache` 里；传 None 时在本次调用内新建。

    参数：project_root —— 项目根目录
    参数：rules        —— 规则组列表
    参数：cache        —— {源文件绝对路径: 内容}，可选；会被就地更新
    返回：list[dict]，每个 Result 含 doc / name / type / file / status /
          location / message
    抛出：RuleError —— 规则组结构不对，或某条符号规则不合法
    """
    if cache is None:
        cache = {}
    results = []
    for index, group in enumerate(rules, 1):
        doc, symbols = _group_parts(
            group, t("symbols.rule.group_where", language, index=index), language)
        for symbol in symbols:
            results.append(_check_symbol(project_root, doc, symbol, cache, language))
    return results


def format_report(results, quiet=False, language=doc_common.DEFAULT_LANGUAGE):
    """把检查结果排成人读文本，按文档分组。

    每组先一行 `文档：<doc>`，随后每条结果两行：结果行
    `[PASS] [class     ] APP_Collect`（类型左对齐补齐到 10 个字符），下一行以
    `->` 开头，PASS 写位置，FAIL / SKIP 写原因。FAIL 的原因里带源文件的相对路径
    （找不到符号时写成「源文件里没有找到结构体：Dev_t（a.h）」），在长报告里也能
    一眼定位到要确认的源文件；源文件不存在时写明「文件已移动？」，存在但读不出时
    单独说明。最后一行是 `汇总：N PASS / M FAIL / K SKIP`。文档顺序与结果顺序一致。

    参数：results —— `check` 的返回值
    参数：quiet   —— True 时只返回最后的汇总行
    返回：str，多行文本（不含结尾换行）
    """
    summary = t("symbols.report.summary", language,
                passed=sum(1 for item in results if item["status"] == PASS),
                failed=sum(1 for item in results if item["status"] == FAIL),
                skipped=sum(1 for item in results if item["status"] == SKIP))
    if quiet:
        return summary
    lines = []
    current_doc = None  # 上一条结果所属的文档，用来切分组
    for item in results:
        if item["doc"] != current_doc:
            lines.append(t("symbols.report.doc", language, doc=item["doc"]))
            current_doc = item["doc"]
        lines.append("[%s] [%-10s] %s" % (item["status"], item["type"], item["name"]))
        if item["status"] == PASS:
            lines.append("-> %s" % item["location"])
        else:
            lines.append("-> %s" % item["message"])
    lines.append(summary)
    return "\n".join(lines)


def _write_json(path, results):
    """把结果写成 JSON 文件：`{"summary": {...}, "results": [...]}`。

    父目录不存在时自动创建。这是本脚本唯一的写文件动作，只在 `--json-out`
    显式给出时调用。写失败（目录建不出来、文件写不进去）向上抛 OSError，
    由 `main` 按「用法错误」返回退出码 2。

    参数：path    —— 输出文件路径
    参数：results —— `check` 的返回值
    返回：无返回值
    抛出：OSError —— 目录建不出来或文件写不进去
    """
    summary = {
        "total": len(results),
        "passed": sum(1 for item in results if item["status"] == PASS),
        "failed": sum(1 for item in results if item["status"] == FAIL),
        "skipped": sum(1 for item in results if item["status"] == SKIP),
    }
    parent = os.path.dirname(os.path.abspath(path))
    if parent and not os.path.isdir(parent):
        os.makedirs(parent, exist_ok=True)
    # 先写同目录唯一临时文件再 os.replace；中途失败不会留下半截 JSON，
    # 也不会覆盖用户已有的 <path>.tmp。
    temp = None
    try:
        fd, temp = tempfile.mkstemp(
            prefix=os.path.basename(path) + ".", suffix=".tmp",
            dir=parent or ".")
        os.close(fd)
        with open(temp, "w", encoding="utf-8", newline="\n") as fh:
            json.dump({"summary": summary, "results": results}, fh,
                      ensure_ascii=False, indent=2)
            fh.write("\n")
        os.replace(temp, path)
        temp = None
    except OSError:
        if temp is not None:
            try:
                os.remove(temp)
            except OSError:
                pass
        raise


def main(argv=None):
    """命令行入口。

    解析参数后依次：读规则表 → 检查 → 打印报告 →（可选）写 JSON。相对
    `--rules` 按项目根解析；没给 `--rules` 时用
    `<项目根>/tools/doc_kit/doc_symbols.json`，这个默认文件不存在时打印
    「没有规则表」并按空表处理，退出码 0；显式给的 `--rules` 文件不存在则是
    规则错误，退出码 1。规则表为空时只打印一句提示，退出码 0。

    参数：argv —— 参数列表（不含程序名）；None 时用 `sys.argv[1:]`
    返回：int，退出码 0 / 1 / 2，含义见模块 docstring
    """
    doc_common.reconfigure_stdio()
    if argv is None:
        argv = sys.argv[1:]
    parser = argparse.ArgumentParser(
        prog="doc_symbols.py",
        description=t("symbols.cli.description", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--root", default=".",
                        help=t("symbols.cli.root_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--rules", default=None,
                        help=t("symbols.cli.rules_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--json-out", default=None,
                        help=t("symbols.cli.json_help", doc_common.DEFAULT_LANGUAGE))
    parser.add_argument("--quiet", action="store_true",
                        help=t("symbols.cli.quiet_help", doc_common.DEFAULT_LANGUAGE))
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:  # argparse 的用法错误与 --help 都走 SystemExit
        return 0 if exc.code == 0 else 2

    root = os.path.abspath(args.root)
    try:
        config = doc_common.load_config(root)
    except doc_common.ConfigError:
        config = {}
    language = doc_common.language_of(config)
    rules_path = args.rules
    if rules_path is None:
        rules_path = os.path.join(root, *DEFAULT_RULES_FILE.split("/"))
        # 默认规则表不存在不是错误：当作空规则表，提示一句后退出 0。
        if not os.path.isfile(rules_path):
            print(t("symbols.cli.no_rules", language, path=rules_path))
            return 0
    elif not os.path.isabs(rules_path):
        rules_path = os.path.join(root, rules_path)

    try:
        rules = load_rules(rules_path, language)
        results = check(root, rules, language=language)
    except RuleError as exc:
        print(str(exc), file=sys.stderr)
        return 1

    if not rules:
        print(t("symbols.cli.empty_rules", language))
    else:
        print(format_report(results, quiet=args.quiet, language=language))

    if args.json_out is not None:
        try:
            _write_json(args.json_out, results)
        except OSError as exc:
            print(t("symbols.cli.json_write_failed", language, error=exc), file=sys.stderr)
            return 2

    if any(item["status"] == FAIL for item in results):
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
