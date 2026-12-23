"""doc-kit 的双语消息目录与取词函数。

所有面向用户的运行时文案集中在这里：安装器输出与错误、lint 规则说明、
符号检查结果、钩子注入文本与守卫提醒。其它脚本只通过 `t(key, language,
**kwargs)` 取词，不再各自写死中文或英文。

本模块是**唯一允许出现 CJK 运行时字符串**的模块（另一处豁免是
`doc_common` 的中文剖面数据，由 allowlist 逐条列明）。`MESSAGES` 的每个键
必须同时有 `zh` 与 `en` 两个非空值，测试逐项检查。

占位符用 `%(name)s` 命名形式，`t()` 用 `template % kwargs` 渲染；没有
kwargs 时原样返回模板。这样与仓库现有 `%` 格式化风格一致，也不会和
文档里的 `{{...}}` 冲突。
"""
from __future__ import annotations

LANGUAGES = ("zh", "en")  # 支持的语言代码，与 doc_common.LANGUAGES 保持一致
DEFAULT_LANGUAGE = "zh"   # 未指定或语言非法时的回落

# 消息键 -> {"zh": 模板, "en": 模板}。键按模块分段（install / lint / hooks /
# symbols / common），后段用点号继续细分，便于查找与测试。
MESSAGES = {
    "test.greeting": {"zh": "你好，%(name)s", "en": "Hello, %(name)s"},

    # ---- doc_common：配置读取与校验 ----
    "common.profile.unknown_language": {
        "zh": "未知的语言：%(value)s（可选：%(languages)s）",
        "en": "Unknown language: %(value)s (choose from: %(languages)s)"},
    "common.config.not_file": {
        "zh": "配置文件不是普通文件：%(path)s",
        "en": "Config path is not a regular file: %(path)s"},
    "common.config.missing": {
        "zh": "配置文件不存在：%(path)s",
        "en": "Config file does not exist: %(path)s"},
    "common.config.unreadable": {
        "zh": "配置文件无法读取：%(path)s（%(error)s）",
        "en": "Config file cannot be read: %(path)s (%(error)s)"},
    "common.config.not_utf8": {
        "zh": "配置文件不是 UTF-8 编码：%(path)s（%(error)s）",
        "en": "Config file is not UTF-8: %(path)s (%(error)s)"},
    "common.config.bad_json": {
        "zh": "配置文件不是合法 JSON：%(path)s（%(error)s）",
        "en": "Config file is not valid JSON: %(path)s (%(error)s)"},
    "common.config.top_level_not_object": {
        "zh": "配置文件顶层必须是 JSON 对象：%(path)s",
        "en": "Config file top level must be a JSON object: %(path)s"},
    "common.config.bad_language": {
        "zh": "配置文件里的 language 必须是 %(languages)s 之一：%(value)r（%(path)s）",
        "en": "Config language must be one of %(languages)s: %(value)r (%(path)s)"},
    "common.config.bad_docs_root": {
        "zh": "配置文件里的 docs_root 必须是非空字符串：%(value)r（%(path)s）",
        "en": "Config docs_root must be a non-empty string: %(value)r (%(path)s)"},
    "common.config.bad_exclude": {
        "zh": "配置文件里的 exclude 必须是字符串列表：%(value)r（%(path)s）",
        "en": "Config exclude must be a list of strings: %(value)r (%(path)s)"},
    "common.config.bad_memory_keywords": {
        "zh": "配置文件里的 memory_keywords 必须是字符串列表：%(value)r（%(path)s）",
        "en": "Config memory_keywords must be a list of strings: %(value)r (%(path)s)"},
    "common.config.bad_guard": {
        "zh": "配置文件里的 guard 必须是对象：%(value)r（%(path)s）",
        "en": "Config guard must be an object: %(value)r (%(path)s)"},
    "common.config.bad_flow": {
        "zh": "配置文件里的 flow 必须是对象：%(value)r（%(path)s）",
        "en": "Config flow must be an object: %(value)r (%(path)s)"},
    "common.config.bad_flow_modules": {
        "zh": "配置文件里的 flow.modules 必须是列表：%(value)r（%(path)s）",
        "en": "Config flow.modules must be a list: %(value)r (%(path)s)"},
    "common.config.bad_flow_module": {
        "zh": "配置文件里的 flow.modules 每项必须是对象：%(value)r（%(path)s）",
        "en": "Each flow.modules entry must be an object: %(value)r (%(path)s)"},
    "common.config.bad_flow_module_paths": {
        "zh": "配置文件里的 flow.modules 的 paths 必须是字符串列表：%(value)r（%(path)s）",
        "en": "Config flow.modules paths must be a list of strings: %(value)r (%(path)s)"},
    "common.config.bad_flow_test_paths": {
        "zh": "配置文件里的 flow.test_paths 必须是字符串列表：%(value)r（%(path)s）",
        "en": "Config flow.test_paths must be a list of strings: %(value)r (%(path)s)"},
    "common.config.bad_flow_trace_level": {
        "zh": "配置文件里的 flow.trace_level 只能是 warning / error：%(value)r（%(path)s）",
        "en": "Config flow.trace_level must be warning or error: %(value)r (%(path)s)"},
    "common.config.bad_flow_escalate_files": {
        "zh": "配置 flow.escalate_files 必须是正整数：%r（%(path)s）",
        "en": "Config flow.escalate_files must be a positive integer: %r (%(path)s)"},
    "common.config.bad_flow_bool": {
        "zh": "配置文件里的 flow.%(option)s 必须是布尔值：%(value)r（%(path)s）",
        "en": "Config flow.%(option)s must be a boolean: %(value)r (%(path)s)"},
    "common.config.bad_rules": {
        "zh": "配置文件里的 rules 必须是对象：%(path)s",
        "en": "Config rules must be an object: %(path)s"},
    "common.config.bad_rule_level": {
        "zh": "配置文件里规则 %(rule)s 的级别 %(level)r 非法（只能是 error / warning / off）：%(path)s",
        "en": "Config rule %(rule)s has an invalid level %(level)r (allowed: error / warning / off): %(path)s"},
    "common.config.bad_limits": {
        "zh": "配置文件里的 limits 必须是对象：%(path)s",
        "en": "Config limits must be an object: %(path)s"},
    "common.config.bad_limit_value": {
        "zh": "配置文件里 limits.%(limit)s 必须是正整数：%(value)r（%(path)s）",
        "en": "Config limits.%(limit)s must be a positive integer: %(value)r (%(path)s)"},

    # ---- doc_symbols：规则表校验 ----
    "symbols.rule.not_object": {
        "zh": "%(where)s：必须是 JSON 对象",
        "en": "%(where)s: must be a JSON object"},
    "symbols.rule.missing_doc": {
        "zh": "%(where)s：缺少字符串字段 doc",
        "en": "%(where)s: missing string field doc"},
    "symbols.rule.bad_symbols": {
        "zh": "%(where)s：symbols 必须是列表",
        "en": "%(where)s: symbols must be a list"},
    "symbols.rule.group_where": {
        "zh": "规则表第 %(index)d 组",
        "en": "Rule table group #%(index)d"},
    "symbols.rule.symbol_where": {
        "zh": "规则表第 %(index)d 个符号（%(name)s）",
        "en": "Rule table symbol #%(index)d (%(name)s)"},
    "symbols.rule.symbol_not_object": {
        "zh": "规则表第 %(index)d 个符号（?）：必须是 JSON 对象",
        "en": "Rule table symbol #%(index)d (?): must be a JSON object"},
    "symbols.rule.missing_name": {
        "zh": "%(where)s：缺少字符串字段 name",
        "en": "%(where)s: missing string field name"},
    "symbols.rule.missing_type": {
        "zh": "%(where)s：缺少字符串字段 type",
        "en": "%(where)s: missing string field type"},
    "symbols.rule.unknown_type": {
        "zh": "%(where)s：未知的类型 %(type)r",
        "en": "%(where)s: unknown type %(type)r"},
    "symbols.rule.regex_missing_pattern": {
        "zh": "%(where)s：regex 类型缺少字符串字段 pattern",
        "en": "%(where)s: regex type is missing the string field pattern"},
    "symbols.rule.bad_field_name": {
        "zh": "%(where)s：%(type)s 类型的 name 必须写成「结构体名.字段名」，两段都不能为空",
        "en": "%(where)s: %(type)s type name must be \"Struct.field\"; neither part may be empty"},
    "symbols.rule.missing_file": {
        "zh": "%(where)s：缺少字符串字段 file",
        "en": "%(where)s: missing string field file"},
    "symbols.rule.file_missing": {
        "zh": "规则文件不存在：%(path)s",
        "en": "Rule file does not exist: %(path)s"},
    "symbols.rule.file_unreadable": {
        "zh": "规则文件无法读取：%(path)s（%(error)s）",
        "en": "Rule file cannot be read: %(path)s (%(error)s)"},
    "symbols.rule.file_not_utf8": {
        "zh": "规则文件不是 UTF-8 编码：%(path)s（%(error)s）",
        "en": "Rule file is not UTF-8: %(path)s (%(error)s)"},
    "symbols.rule.file_bad_json": {
        "zh": "规则文件不是合法 JSON：%(path)s（%(error)s）",
        "en": "Rule file is not valid JSON: %(path)s (%(error)s)"},
    "symbols.rule.file_top_level": {
        "zh": "规则文件顶层必须是 JSON 对象：%(path)s",
        "en": "Rule file top level must be a JSON object: %(path)s"},
    "symbols.rule.file_rules_not_list": {
        "zh": "规则文件里的 rules 必须是列表：%(path)s",
        "en": "Rule file rules must be a list: %(path)s"},

    # ---- doc_symbols：单条符号检查 ----
    "symbols.check.missing_pattern": {
        "zh": "符号 %(name)s（regex）缺少字符串字段 pattern",
        "en": "Symbol %(name)s (regex) is missing the string field pattern"},
    "symbols.check.bad_pattern": {
        "zh": "符号 %(name)s（regex）的 pattern 不是合法正则：%(error)s",
        "en": "Symbol %(name)s (regex) pattern is not a valid regex: %(error)s"},
    "symbols.check.doc_symbol_not_object": {
        "zh": "文档 %(doc)s 的符号规则必须是 JSON 对象：%(symbol)r",
        "en": "Symbol rule for document %(doc)s must be a JSON object: %(symbol)r"},
    "symbols.check.doc_symbol_missing_name": {
        "zh": "文档 %(doc)s 的符号规则缺少字符串字段 name：%(symbol)r",
        "en": "Symbol rule for document %(doc)s is missing the string field name: %(symbol)r"},
    "symbols.check.doc_symbol_missing_type": {
        "zh": "文档 %(doc)s 的符号 %(name)s 缺少字符串字段 type",
        "en": "Symbol %(name)s in document %(doc)s is missing the string field type"},
    "symbols.check.doc_symbol_missing_file": {
        "zh": "文档 %(doc)s 的符号 %(name)s 缺少字符串字段 file",
        "en": "Symbol %(name)s in document %(doc)s is missing the string field file"},
    "symbols.check.source_outside": {
        "zh": "源文件在项目根之外：%(file)s",
        "en": "Source file is outside the project root: %(file)s"},
    "symbols.check.doc_symbol_unknown_type": {
        "zh": "文档 %(doc)s 的符号 %(name)s 使用了未知类型：%(type)r",
        "en": "Symbol %(name)s in document %(doc)s uses an unknown type: %(type)r"},

    # ---- doc_symbols：结果与报告 ----
    "symbols.result.example": {"zh": "示例条目，不检查", "en": "Example entry; not checked"},
    "symbols.result.file_exists": {"zh": "文件存在", "en": "File exists"},
    "symbols.result.file_missing": {
        "zh": "文件不存在：%(file)s（文件已移动？）",
        "en": "File does not exist: %(file)s (moved?)"},
    "symbols.result.source_unreadable": {
        "zh": "源文件存在但无法读取：%(file)s",
        "en": "Source file exists but cannot be read: %(file)s"},
    "symbols.result.source_missing": {
        "zh": "源文件不存在：%(file)s（文件已移动？）",
        "en": "Source file does not exist: %(file)s (moved?)"},
    "symbols.result.not_found": {
        "zh": "源文件里没有找到%(label)s：%(name)s（%(file)s）",
        "en": "Cannot find %(label)s in source file: %(name)s (%(file)s)"},
    "symbols.result.found": {"zh": "找到%(label)s", "en": "Found %(label)s"},
    "symbols.report.summary": {
        "zh": "汇总：%(passed)d PASS / %(failed)d FAIL / %(skipped)d SKIP",
        "en": "Summary: %(passed)d PASS / %(failed)d FAIL / %(skipped)d SKIP"},
    "symbols.report.doc": {"zh": "文档：%(doc)s", "en": "Document: %(doc)s"},
    "symbols.cli.no_rules": {
        "zh": "没有规则表：%(path)s（跳过符号检查）",
        "en": "No rule file: %(path)s (skipping symbol checks)"},
    "symbols.cli.empty_rules": {
        "zh": "规则表为空，没有要检查的符号",
        "en": "Rule table is empty; nothing to check"},
    "symbols.cli.json_write_failed": {
        "zh": "JSON 结果写入失败：%(error)s",
        "en": "Failed to write JSON result: %(error)s"},
    "symbols.cli.description": {
        "zh": "doc-kit 符号存在性检查",
        "en": "doc-kit symbol existence checks"},
    "symbols.cli.root_help": {
        "zh": "项目根目录（默认当前目录）",
        "en": "Project root (default: current directory)"},
    "symbols.cli.rules_help": {
        "zh": "规则表路径（默认 <项目根>/tools/doc_kit/doc_symbols.json）",
        "en": "Rule file path (default: <project>/tools/doc_kit/doc_symbols.json)"},
    "symbols.cli.json_help": {
        "zh": "把结果写成 JSON 到这个路径（不给就不写文件）",
        "en": "Write results as JSON to this path (no file unless given)"},
    "symbols.cli.quiet_help": {
        "zh": "只输出最后的汇总行",
        "en": "Print only the summary line"},

    # ---- doc_symbols：类型说明 ----
    "symbols.type.file": {"zh": "文件", "en": "file"},
    "symbols.type.class": {"zh": "类", "en": "class"},
    "symbols.type.struct": {"zh": "结构体", "en": "struct"},
    "symbols.type.function": {"zh": "函数", "en": "function"},
    "symbols.type.field": {"zh": "字段", "en": "field"},
    "symbols.type.field_func": {"zh": "函数指针字段", "en": "function-pointer field"},
    "symbols.type.variable": {"zh": "变量", "en": "variable"},
    "symbols.type.macro": {"zh": "宏", "en": "macro"},
    "symbols.type.enum": {"zh": "枚举", "en": "enum"},
    "symbols.type.regex": {"zh": "正则匹配", "en": "regex match"},

    # ---- doc_lint：规则名称 ----
    "lint.rule.D01": {"zh": "文档头元信息", "en": "Document header metadata"},
    "lint.rule.S01": {"zh": "骨架完整性", "en": "Skeleton completeness"},
    "lint.rule.S02": {"zh": "经验记忆必备四章", "en": "Experience memory required chapters"},
    "lint.rule.S03": {"zh": "进度记忆三章与顺序", "en": "Progress memory chapters and order"},
    "lint.rule.I01": {"zh": "索引可达性", "en": "Index reachability"},
    "lint.rule.I02": {"zh": "索引体量预算", "en": "Index size budget"},
    "lint.rule.I03": {"zh": "归档阈值提醒", "en": "Archive threshold reminder"},
    "lint.rule.L01": {"zh": "相对链接目标存在", "en": "Relative link target exists"},
    "lint.rule.L02": {"zh": "锚点可解析", "en": "Anchor resolves"},
    "lint.rule.M01": {"zh": "经验条目格式", "en": "Experience entry format"},
    "lint.rule.M02": {"zh": "经验条目带判据", "en": "Experience entry has criteria"},
    "lint.rule.M03": {"zh": "章节 ↔ 目录索引同步", "en": "Chapters synced with contents"},
    "lint.rule.M04": {"zh": "路由表可解析", "en": "Routing table parses"},
    "lint.rule.M05": {"zh": "进度条目与编号", "en": "Progress entries and numbers"},
    "lint.rule.M06": {"zh": "已执行条数", "en": "Completed entry count"},
    "lint.rule.M07": {"zh": "单条进度体量", "en": "Single progress entry size"},
    "lint.rule.M08": {"zh": "经验记忆体量", "en": "Experience memory size"},
    "lint.rule.M09": {"zh": "草稿本不入库", "en": "Scratchpad not tracked"},
    "lint.rule.C01": {"zh": "检查文档编号唯一", "en": "Review issue ids unique"},
    "lint.rule.C02": {"zh": "决策项引用有效", "en": "Decision references valid"},
    "lint.rule.T01": {"zh": "模板占位符残留", "en": "Template placeholders left"},

    # ---- doc_lint：规则消息 ----
    "lint.read.message": {
        "zh": "文件无法按 UTF-8 解码，已跳过检查",
        "en": "File cannot be decoded as UTF-8; skipped"},
    "lint.i01.unreachable": {
        "zh": "没有从 index.md 链接到本文档",
        "en": "This document is not linked from index.md"},
    "lint.l01.unbracketed": {
        "zh": "链接目标含空格且没有用尖括号包起来：请写成 `<路径 含空格>` 或把空格写成 %%20：%(raw)s",
        "en": "Link target contains spaces but is not wrapped in angle brackets; write `<path with spaces>` or encode spaces as %%20: %(raw)s"},
    "lint.l01.missing": {
        "zh": "相对链接目标不存在：%(path)s",
        "en": "Relative link target does not exist: %(path)s"},
    "lint.l02.bad_anchor": {
        "zh": "锚点无法解析：%(anchor)s",
        "en": "Anchor cannot be resolved: %(anchor)s"},
    "lint.m01.bad_entry": {
        "zh": "主题章节「%(title)s」的条目必须以「- YYYY-MM-DD：」开头",
        "en": "Entries under topic chapter \"%(title)s\" must start with \"- YYYY-MM-DD:\""},
    "lint.m02.missing_criteria": {
        "zh": "经验条目缺少判据（含缩进续行在内都没有判据关键词）",
        "en": "Experience entry has no criteria (no criteria keyword in the entry or its continuation lines)"},
    "lint.m03.missing_index": {
        "zh": "主题章节「%(title)s」没有在目录索引里登记锚点链接 #%(slug)s",
        "en": "Topic chapter \"%(title)s\" has no anchor link #%(slug)s in the contents section"},
    "lint.m04.bad_route_row": {
        "zh": "路由表这一行没有任何单元格能匹配到现有二级章节",
        "en": "No cell in this routing row matches an existing level-2 chapter"},
    "lint.m05.duplicate": {
        "zh": "进度条目编号 %(number)d 重复",
        "en": "Duplicate progress entry number %(number)d"},
    "lint.m05.increasing": {
        "zh": "进度条目编号 %(number)d 比上一条 %(previous)d 大，应按从大到小排列",
        "en": "Progress entry number %(number)d is greater than the previous %(previous)d; order should be descending"},
    "lint.m05.old_format": {
        "zh": "进度条目使用了旧写法，应写成「- 编号（日期）」",
        "en": "Progress entry uses the legacy format; write \"- number (date)\""},
    "lint.m06.too_many": {
        "zh": "「已执行」有 %(count)d 条，超过 %(limit)d 条上限；请把较早的条目删除或归档",
        "en": "The completed section has %(count)d entries, over the limit of %(limit)d; delete or archive older entries"},
    "lint.m07.too_long": {
        "zh": "进度条目 %(number)d 有 %(count)d 行，超过单条 %(limit)d 行的上限；细节应下沉到检查文档 / 任务文档",
        "en": "Progress entry %(number)d has %(count)d lines, over the limit of %(limit)d; move details to a review or task document"},
    "lint.m08.total_too_long": {
        "zh": "经验记忆全文 %(total)d 行，超过 %(limit)d 行上限",
        "en": "Experience memory has %(total)d lines, over the limit of %(limit)d"},
    "lint.m08.chapter_too_long": {
        "zh": "章节「%(title)s」正文 %(count)d 行，超过 %(limit)d 行上限",
        "en": "Chapter \"%(title)s\" has %(count)d lines, over the limit of %(limit)d"},
    "lint.m09.tracked": {
        "zh": "草稿本已被 git 跟踪，草稿本不应入库（请 `git rm --cached` 后加入 .gitignore）",
        "en": "The scratchpad is tracked by git; run `git rm --cached` and add it to .gitignore"},
    "lint.m09.not_ignored": {
        "zh": "草稿本没有被 .gitignore 忽略，存在被误提交的风险",
        "en": "The scratchpad is not ignored by .gitignore and may be committed by mistake"},
    "lint.c01.duplicate": {
        "zh": "问题编号 %(id)s 重复（首次出现在第 %(line)d 行）",
        "en": "Issue id %(id)s is duplicated (first seen on line %(line)d)"},
    "lint.c02.missing_ref": {
        "zh": "决策项引用了不存在的问题编号 %(id)s（本文档没有对应的三级标题）",
        "en": "Decision references missing issue id %(id)s (no matching level-3 heading in this document)"},
    "lint.s01.missing_required": {
        "zh": "缺少必需的骨架文档 %(path)s，请重跑安装器补建",
        "en": "Required skeleton document is missing: %(path)s; rerun the installer to create it"},
    "lint.s01.missing": {
        "zh": "缺少骨架文档 %(path)s，建议重跑安装器补建",
        "en": "Skeleton document is missing: %(path)s; rerun the installer to create it"},
    "lint.s02.missing_chapter": {
        "zh": "经验记忆缺少二级章节「%(chapter)s」",
        "en": "Experience memory is missing the level-2 chapter \"%(chapter)s\""},
    "lint.s03.missing_chapter": {
        "zh": "进度记忆缺少二级章节「%(chapter)s」",
        "en": "Progress memory is missing the level-2 chapter \"%(chapter)s\""},
    "lint.s03.bad_order": {
        "zh": "进度记忆的三章顺序应为「%(chapters)s」",
        "en": "Progress memory chapters should be in this order: %(chapters)s"},
    "lint.i02.long_lines": {
        "zh": "索引有 %(count)d 行超过 %(limit)d 字符（最长 %(longest)d 字符）",
        "en": "The index has %(count)d lines over %(limit)d characters (longest: %(longest)d)"},
    "lint.i02.too_large": {
        "zh": "索引全文 %(total)d 字符，超过预算 %(limit)d 字符",
        "en": "The index has %(total)d characters, over the budget of %(limit)d"},
    "lint.i03.task_archive": {
        "zh": "任务索引有 %(count)d 条已完成任务满足归档条件（早于 %(days)d 天或主表超过 %(keep)d 条）；请运行 `doc-kit flow archive --apply` 自动归档（AI 检测到后自行执行，无需用户输入命令）",
        "en": "%(count)d completed task rows meet the archive thresholds (older than %(days)d days or more than %(keep)d rows in the main table); run `doc-kit flow archive --apply` to archive them automatically (AI runs this when detected; no user command needed)"},
    "lint.i03.progress_archive": {
        "zh": "进度记忆主文件有 %(count)d 条已执行，超过保留上限 %(keep)d 条；请运行 `doc-kit flow archive --apply` 自动归档（AI 检测到后自行执行，无需用户输入命令）",
        "en": "The main progress memory has %(count)d completed entries, over the retention limit of %(keep)d; run `doc-kit flow archive --apply` to archive them automatically (AI runs this when detected; no user command needed)"},
    "lint.d01.missing_h1": {
        "zh": "文档头缺少一级标题（第一个非空行应为 `# 标题`）",
        "en": "Document header is missing a level-1 heading (the first non-empty line should be `# Title`)"},
    "lint.d01.missing_date": {
        "zh": "文档头前 30 行缺少更新日期（YYYY-MM-DD）",
        "en": "Document header has no update date (YYYY-MM-DD) in the first 30 lines"},
    "lint.t01.placeholder": {
        "zh": "模板占位符残留：%(marker)s",
        "en": "Template placeholder left: %(marker)s"},

    # ---- doc_lint：命令行与报告 ----
    "lint.cli.description": {"zh": "doc-kit 文档自检", "en": "doc-kit document self-check"},
    "lint.cli.init_description": {"zh": "生成 doc-kit 的默认配置", "en": "Write the default doc-kit config"},
    "lint.cli.root_help": {"zh": "项目根目录（默认当前目录）", "en": "Project root (default: current directory)"},
    "lint.cli.config_help": {
        "zh": "配置文件路径（默认 <项目根>/tools/doc_kit/config.json）",
        "en": "Config file path (default: <project>/tools/doc_kit/config.json)"},
    "lint.cli.json_help": {"zh": "以 JSON 输出结果", "en": "Print results as JSON"},
    "lint.cli.only_help": {"zh": "只跑这些规则，规则号用逗号分隔", "en": "Run only these rules (comma-separated ids)"},
    "lint.cli.strict_help": {"zh": "有 warning 时也以退出码 1 结束", "en": "Exit 1 on warnings too"},
    "lint.cli.quiet_help": {
        "zh": "文本输出里不列出 warning 行（汇总照常计数）",
        "en": "Do not list warning lines in text output (still counted in the summary)"},
    "lint.cli.ignore_baseline_help": {"zh": "忽略基线，全部照报", "en": "Ignore the baseline and report everything"},
    "lint.cli.write_baseline_help": {
        "zh": "把当前发现写入基线，只打印基线路径后退出",
        "en": "Write current findings to the baseline, print its path, and exit"},
    "lint.cli.file_help": {
        "zh": "只检查给定文件（可重复，每次可给多个；相对路径按当前工作目录解释）",
        "en": "Check only the given files (repeatable; relative paths use the current directory)"},
    "lint.cli.staged_help": {"zh": "只检查 git 已暂存的文档", "en": "Check only staged documents"},
    "lint.cli.target_config_help": {
        "zh": "目标配置文件路径（默认 <项目根>/tools/doc_kit/config.json）",
        "en": "Target config file path (default: <project>/tools/doc_kit/config.json)"},
    "lint.cli.init_exists": {
        "zh": "配置文件已存在，不覆盖：%(path)s",
        "en": "Config file already exists; not overwritten: %(path)s"},
    "lint.cli.init_failed": {
        "zh": "配置文件写入失败：%(error)s",
        "en": "Failed to write config file: %(error)s"},
    "lint.cli.baseline_failed": {
        "zh": "基线文件写入失败：%(error)s",
        "en": "Failed to write baseline file: %(error)s"},
    "lint.cli.not_git": {
        "zh": "当前项目不在 git 仓库里，不能用 --staged",
        "en": "This project is not inside a git repository; --staged cannot be used"},
    "lint.cli.git_list_failed": {
        "zh": "无法获取 git 暂存列表：%(error)s",
        "en": "Failed to get the staged file list from git: %(error)s"},
    "lint.git.unavailable": {
        "zh": "git 命令不可用（退出码 127）",
        "en": "git is unavailable (exit code 127)"},
    "lint.git.inside_failed": {
        "zh": "git rev-parse --is-inside-work-tree 执行失败（退出码 %(code)d）：%(error)s",
        "en": "git rev-parse --is-inside-work-tree failed (exit code %(code)d): %(error)s"},
    "lint.git.toplevel_failed": {
        "zh": "git rev-parse --show-toplevel 执行失败（退出码 %(code)d）：%(error)s",
        "en": "git rev-parse --show-toplevel failed (exit code %(code)d): %(error)s"},
    "lint.git.toplevel_empty": {
        "zh": "git rev-parse --show-toplevel 没有输出仓库根目录",
        "en": "git rev-parse --show-toplevel printed no repository root"},
    "lint.git.diff_failed": {
        "zh": "git diff --cached 执行失败（退出码 %(code)d）：%(error)s",
        "en": "git diff --cached failed (exit code %(code)d): %(error)s"},
    "lint.cli.skip_outside": {
        "zh": "跳过不在文档根下的文件：%(path)s",
        "en": "Skipping file outside the documents root: %(path)s"},
    "lint.config.unknown_rule": {
        "zh": "配置里出现未知的规则号：%(id)s",
        "en": "Unknown rule id in config: %(id)s"},
    "lint.config.unknown_only": {
        "zh": "未知的规则号：%(id)s",
        "en": "Unknown rule id: %(id)s"},
    "lint.baseline.unreadable": {
        "zh": "基线文件无法读取，按没有基线继续：%(path)s（%(error)s）",
        "en": "Baseline file cannot be read; continuing without it: %(path)s (%(error)s)"},
    "lint.baseline.bad_format": {
        "zh": "基线文件格式不正确，按没有基线继续：%(path)s",
        "en": "Baseline file has an invalid format; continuing without it: %(path)s"},
    "install.list_separator": {"zh": "、", "en": ", "},
    "install.cli.description": {
        "zh": "doc-kit 安装器：把文档驱动开发套件装进一个项目；也可以 `doc-kit init`（原地安装）、"
              "`doc-kit upgrade`、`doc-kit uninstall`",
        "en": "doc-kit installer: install the document-driven development kit into a project; "
              "also `doc-kit init`, `doc-kit upgrade`, `doc-kit uninstall`"},
    "install.cli.target_help": {
        "zh": "目标项目根目录（默认：当前目录）",
        "en": "Target project root (default: current directory)"},
    "install.cli.language_help": {
        "zh": "资产语言：zh（中文，默认）/ en（English）；升级切换时只替换套件文件，不动项目文档",
        "en": "Asset language: zh (default) / en; switching on upgrade replaces kit files only"},
    "install.cli.docs_root_help": {
        "zh": "文档根的相对路径（默认：中文 docs/开发文档，英文 docs）",
        "en": "Relative documents root (default: docs for en; zh keeps its localized default)"},
    "install.cli.preset_help": {
        "zh": "预设名，逗号分隔；默认一个都不装（c-cpp-embedded / windows-powershell 可用，none 表示不装）",
        "en": "Preset names, comma-separated; none are installed by default "
              "(c-cpp-embedded / windows-powershell; none means no preset)"},
    "install.cli.hooks_help": {
        "zh": "是否安装钩子：on（默认）/ off（已装的删掉）",
        "en": "Install hooks: on (default) / off (remove installed ones)"},
    "install.cli.settings_help": {
        "zh": "钩子写入的设置文件：project（默认，可提交）/ local（不入库）",
        "en": "Settings file for hooks: project (default, committable) / local (not committed)"},
    "install.cli.python_cmd_help": {
        "zh": "固定钩子解释器（如 \"py -3\"，走 exec form）；auto 表示回到跨平台壳形式",
        "en": "Fixed hook interpreter (e.g. \"py -3\", exec form); auto returns to the shell form"},
    "install.cli.force_help": {
        "zh": "覆盖项目改过的套件文件；卸载时也删掉项目改过的文件",
        "en": "Overwrite kit files changed by the project; also delete them on uninstall"},
    "install.cli.json_help": {"zh": "与 --dry-run 一起输出 JSON 动作表",
                              "en": "With --dry-run, print the action table as JSON"},
    "install.cli.prune_help": {"zh": "删除清单登记、套件源已不存在且未被项目改过的遗留文件",
                               "en": "Delete leftover files recorded in the manifest, absent from "
                                     "the kit source and unmodified by the project"},
    "install.cli.migrate_help": {"zh": "显式允许 --docs-root 改变，并移动旧文档根",
                                 "en": "Explicitly allow --docs-root to change and move the old root"},
    "install.cli.dry_run_help": {
        "zh": "只打印计划表，不写任何文件（不支持 --uninstall）",
        "en": "Print the plan only, write nothing (not supported with --uninstall)"},
    "install.cli.uninstall_help": {
        "zh": "卸载：删掉本套件安装的文件，保留项目内容",
        "en": "Uninstall: remove kit-installed files and keep project content"},
    "install.cli.yes_help": {
        "zh": "跳过交互：不问可选依赖与冲突，按默认值安装（缺失的 superpowers 会直接安装）",
        "en": "Skip prompts: use defaults for optional deps and conflicts "
              "(install superpowers if missing)"},
    "install.answer.yes": {"zh": "是", "en": "yes"},
    "install.todo": {
        "zh": "<!-- TODO(doc-init) -->待填写",
        "en": "<!-- TODO(doc-init) -->To be filled"},
    "install.label.new": {"zh": "新建", "en": "create"},
    "install.label.replace_block": {"zh": "替换受管块", "en": "replace managed block"},
    "install.label.append_block": {"zh": "追加受管块", "en": "append managed block"},
    "install.label.replace_ref": {"zh": "替换引用块", "en": "replace reference block"},
    "install.label.insert_ref": {"zh": "插入引用块", "en": "insert reference block"},
    "install.label.add": {"zh": "新增", "en": "add"},
    "install.label.replace": {"zh": "替换", "en": "replace"},
    "install.label.skip": {"zh": "跳过", "en": "skip"},
    "install.label.keep": {"zh": "保留", "en": "keep"},
    "install.label.merge_config": {"zh": "合并配置", "en": "merge config"},
    "install.label.merge": {"zh": "合并", "en": "merge"},
    "install.label.merge_hooks": {"zh": "合并钩子", "en": "merge hooks"},
    "install.label.remove_hooks": {"zh": "移除钩子", "en": "remove hooks"},
    "install.label.none": {"zh": "无", "en": "none"},
    "install.label.clean": {"zh": "清理", "en": "clean"},
    "install.label.remove": {"zh": "移除", "en": "remove"},
    "install.label.migrate": {"zh": "迁移", "en": "migrate"},
    "install.msg.superseded_skill_kept": {
        "zh": "警告：旧 skill %(rel)s 已被项目修改，保留；确认内容后请手动删除",
        "en": "Warning: superseded skill %(rel)s was modified by the project and is kept; "
              "delete it manually after reviewing"},
    "install.msg.prune_modified": {
        "zh": "警告：遗留文件 %(rel)s 被项目改过，未清理；确认后再手工处理",
        "en": "Warning: leftover file %(rel)s was modified by the project and is kept; "
              "review it before removing"},
    "install.msg.preset_removed": {
        "zh": "已移除预设 %(name)s 中仍是原文的 %(count)d 个章节",
        "en": "Removed %(count)d unchanged section(s) from preset %(name)s"},
    "install.msg.preset_kept": {
        "zh": "警告：预设 %(name)s 的章节 %(title)s 已被项目修改，保留；用 doc-kit-init 收敛",
        "en": "Warning: section %(title)s from preset %(name)s was modified by the project "
              "and is kept; use doc-kit-init to reconcile it"},
    "install.msg.leftovers_kept": {
        "zh": "遗留文件（套件源中已不存在，默认保留）：",
        "en": "Leftover files (no longer in the kit source; kept by default):"},
    "install.err.migrate_target_exists": {
        "zh": "迁移目标已存在，拒绝覆盖：%(target)s",
        "en": "The migration target already exists; refusing to overwrite: %(target)s"},
    "install.err.migrate_no_source": {
        "zh": "迁移源不存在，无法迁移：%(source)s",
        "en": "The migration source does not exist: %(source)s"},
    "install.msg.migrated": {"zh": "已迁移文档根：%(old)s → %(new)s",
                             "en": "Migrated docs root: %(old)s -> %(new)s"},
    "install.migrate.requirement_block": {
        "zh": "\n## 需求分析\n\n- [需求分析](%(path)s)\n",
        "en": "\n## Requirements\n\n- [Requirements](%(path)s)\n"},
    "install.version.unknown": {"zh": "未知", "en": "unknown"},
    # ---- doc-kit flow：任务开始 / 检查 / 收尾 ----
    "flow.err.config": {"zh": "读取配置失败：%(error)s",
                        "en": "Failed to read the configuration: %(error)s"},
    "flow.err.no_task": {"zh": "找不到编号为 %(number)s 的任务文档",
                         "en": "No task document found for number %(number)s"},
    "flow.err.state_missing": {"zh": "没有进行中的任务：先运行 doc-kit flow start",
                               "en": "No task in progress; run doc-kit flow start first"},
    "flow.err.no_progress": {"zh": "进度记忆不存在或缺少章节：%(path)s",
                             "en": "Progress memory is missing or lacks the section: %(path)s"},
    "flow.msg.started": {"zh": "已开始任务 %(number)d：%(name)s（%(path)s）",
                         "en": "Started task %(number)d: %(name)s (%(path)s)"},
    "flow.msg.no_base": {"zh": "警告：不是 git 仓库或没有提交，改动相关检查降级为提醒",
                         "en": "Warning: not a git repository or no commit; change-based checks degrade to warnings"},
    "flow.msg.duplicate_tasks": {"zh": "警告：任务导航表里编号 %(numbers)s 重复，已保留第一行",
                                 "en": "Warning: task number(s) %(numbers)s are duplicated; the first row was kept"},
    "flow.msg.number_sep": {"zh": "、", "en": ", "},
    "flow.msg.finding": {"zh": "[%(level)s] %(artifact)s：%(path)s %(hint)s",
                         "en": "[%(level)s] %(artifact)s: %(path)s %(hint)s"},
    "flow.msg.passed": {"zh": "检查通过（提醒项见上）。",
                        "en": "Checks passed (warnings above, if any)."},
    "flow.msg.failed": {"zh": "检查失败：%(count)d 个错误。",
                        "en": "Checks failed: %(count)d error(s)."},
    "flow.msg.closed": {"zh": "任务 %(number)d 已收尾，已在「已执行」写入 %(date)s 的条目骨架",
                        "en": "Task %(number)d closed; a skeleton entry dated %(date)s was added to \"Completed\""},
    "flow.msg.context": {"zh": "任务：TASK-%(number)03d %(title)s",
                         "en": "Task: TASK-%(number)03d %(title)s"},
    "flow.msg.context_module": {"zh": "模块：%(name)s",
                                "en": "Module: %(name)s"},
    "flow.msg.context_link": {"zh": "%(kind)s：%(path)s",
                              "en": "%(kind)s: %(path)s"},
    "flow.msg.context_no_task": {"zh": "当前没有进行中的任务",
                                 "en": "No task is in progress"},
    "flow.msg.context_no_module": {"zh": "路径未匹配任何模块：%(path)s",
                                   "en": "Path does not match any module: %(path)s"},
    "flow.task.show_header": {"zh": "%(identifier)s %(title)s",
                              "en": "%(identifier)s %(title)s"},
    "flow.task.field": {"zh": "%(label)s：%(value)s",
                        "en": "%(label)s: %(value)s"},
    "flow.task.module": {"zh": "模块", "en": "Module"},
    "flow.task.status": {"zh": "状态", "en": "Status"},
    "flow.task.tier": {"zh": "档位", "en": "Tier"},
    "flow.task.list_item": {"zh": "%(identifier)s [%(tier)s] %(title)s（%(status)s）",
                            "en": "%(identifier)s [%(tier)s] %(title)s (%(status)s)"},
    "flow.task.no_match": {"zh": "没有匹配的任务",
                           "en": "No matching tasks"},
    "flow.task.legacy_hint": {
        "zh": "发现 %(count)d 个未登记的旧任务文档；运行 `doc-kit flow task migrate-index` 查看处理建议。",
        "en": "Found %(count)d unregistered legacy task documents; run `doc-kit flow task migrate-index` for guidance."},
    "flow.task.legacy_manual": {
        "zh": "索引已是新格式，但有 %(count)d 个旧任务文档未登记；可用 doc-kit-task 登记，或手动加入归档。",
        "en": "The index is already in the new format, but %(count)d legacy task documents are unregistered; register them with doc-kit-task or move them into an archive."},
    "flow.task.migrate_heading": {"zh": "# 任务列表", "en": "# Tasks"},
    "flow.task.migrate_updated": {"zh": "更新日期：%(date)s",
                                  "en": "Updated: %(date)s"},
    "flow.task.migrate_nav": {"zh": "## 任务导航", "en": "## Task navigation"},
    "flow.task.migrate_note": {
        "zh": "> 旧索引已保存为 `%(history)s`；旧任务文档保留在 `%(task_dir)s/`，只作历史。",
        "en": "> The old index is saved as `%(history)s`; old task documents stay in `%(task_dir)s/` as history."},
    "flow.task.migrate_dry": {
        "zh": "将迁移 %(count)d 个任务；旧索引保存为 %(history)s。加 --apply 执行。",
        "en": "Will migrate %(count)d tasks; the old index is saved as %(history)s. Add --apply to write."},
    "flow.task.migrate_done": {
        "zh": "已迁移 %(count)d 个任务；旧索引保存为 %(history)s。",
        "en": "Migrated %(count)d tasks; the old index is saved as %(history)s."},
    "flow.task.migrate_current": {"zh": "任务索引已是新格式，无需迁移。",
                                  "en": "The task index is already in the new format; nothing to migrate."},
    "flow.task.migrate_no_old": {"zh": "找不到旧的「按实施顺序」任务表。",
                                 "en": "No legacy \"by sequence\" task table was found."},
    "flow.task.migrate_conflict": {
        "zh": "历史索引已存在：%(path)s；请先移走再迁移。",
        "en": "The history index already exists: %(path)s; move it away before migrating."},
    "flow.progress.line": {"zh": "- 当前任务：任务 %(number)d「%(name)s」（`%(path)s`）",
                           "en": "- Current task: Task %(number)d \"%(name)s\" (`%(path)s`)"},
    "flow.progress.line_registry": {"zh": "- 当前任务：TASK-%(number)03d「%(name)s」（`%(path)s`）",
                                    "en": "- Current task: TASK-%(number)03d \"%(name)s\" (`%(path)s`)"},
    "flow.progress.links": {"zh": "- 关联：%(links)s",
                            "en": "- Related: %(links)s"},
    "flow.progress.link_item": {"zh": "%(kind)s `%(path)s`",
                                "en": "%(kind)s `%(path)s`"},
    "flow.progress.link_sep": {"zh": "；", "en": "; "},
    "flow.progress.no_links": {"zh": "- 关联：（登记表未填）",
                               "en": "- Related: (none registered)"},
    "flow.progress.entry_links": {"zh": "  **关联**：%(links)s\n",
                                  "en": "  **Related**: %(links)s\n"},
    "flow.progress.kind.requirement": {"zh": "需求", "en": "Requirement"},
    "flow.progress.kind.design": {"zh": "设计", "en": "Design"},
    "flow.progress.kind.test_case": {"zh": "用例", "en": "Test case"},
    "flow.progress.kind.review": {"zh": "审核", "en": "Review"},
    "flow.progress.kind.plan": {"zh": "计划", "en": "Plan"},
    "flow.progress.files": {"zh": "- 关注文件：（按需补充）",
                            "en": "- Watched files: (fill in as needed)"},
    "flow.progress.decisions": {"zh": "- 待决策：（无）",
                                "en": "- Open decisions: (none)"},
    "flow.archive.help": {"zh": "按阈值归档任务索引与进度记忆",
                          "en": "Archive task index rows and progress entries past thresholds"},
    "flow.archive.apply_help": {"zh": "真正写文件；默认只打印计划",
                                "en": "Write files; without this flag only print the plan"},
    "flow.archive.task_heading": {"zh": "# 任务归档 %(year)s",
                                  "en": "# Task archive %(year)s"},
    "flow.archive.updated": {"zh": "更新日期：%(date)s",
                             "en": "Last updated: %(date)s"},
    "flow.archive.nav": {"zh": "## 任务导航", "en": "## Task navigation"},
    "flow.archive.progress_heading": {"zh": "# 进度记忆归档 %(year)s",
                                      "en": "# Progress archive %(year)s"},
    "flow.archive.progress_note": {
        "zh": "> 本文件保存 `%(main)s` 的 %(year)s 年旧条目归档（按编号倒序）。",
        "en": "> Archived old entries of `%(main)s` for %(year)s (newest first)."},
    "flow.archive.section": {"zh": "归档", "en": "Archive"},
    "flow.archive.link": {"zh": "- [%(name)s](%(target)s)",
                          "en": "- [%(name)s](%(target)s)"},
    "flow.archive.dry": {
        "zh": "待归档：任务索引 %(tasks)d 条，进度记忆 %(entries)d 条；加 --apply 执行。",
        "en": "Pending archive: %(tasks)d task rows, %(entries)d progress entries; add --apply to write."},
    "flow.archive.done": {
        "zh": "已归档：任务索引 %(tasks)d 条，进度记忆 %(entries)d 条。",
        "en": "Archived: %(tasks)d task rows, %(entries)d progress entries."},
    "flow.archive.none": {"zh": "没有满足归档条件的条目。",
                          "en": "Nothing meets the archive thresholds."},
    "flow.err.no_progress_entry": {
        "zh": "进度记忆里找不到条目 %(number)d",
        "en": "Progress entry %(number)d was not found"},
    "flow.progress.none": {"zh": "（无）", "en": "(none)"},
    "flow.hint.task_missing": {"zh": "先运行 doc-kit-task 建任务文档",
                               "en": "Create the task document with doc-kit-task first"},
    "flow.hint.bad_tier": {
        "zh": "任务档位 %(value)r 无效（可选 tweak / native / full / hotfix），已按 full 处理",
        "en": "Invalid task tier %(value)r (choose tweak / native / full / hotfix); treated as full"},
    "flow.hint.tier_required": {
        "zh": "%(tier)s 档位要求填写%(kind)s文档路径",
        "en": "The %(tier)s tier requires a %(kind)s document path"},
    "flow.hint.tweak_plan": {
        "zh": "tweak 档位要求文档列指向任务计划文件",
        "en": "The tweak tier requires the Document column to point to a task plan"},
    "flow.hint.hotfix_record": {
        "zh": "hotfix 档位要求文档列指向错误修正文档",
        "en": "The hotfix tier requires the Document column to point to a bug-fix document"},
    "flow.hint.hotfix_headings": {
        "zh": "错误修正文档缺少必需章节：%(missing)s",
        "en": "The bug-fix document lacks required headings: %(missing)s"},
    "flow.hint.hotfix_index": {
        "zh": "错误修正文档未登记到错误修正索引",
        "en": "The bug-fix document is not registered in the bug-fix index"},
    "flow.hint.test_record": {
        "zh": "改了测试文件，但测试记录里没有 %(date)s 之后的执行记录",
        "en": "Tests changed, but no test record is dated %(date)s or later"},
    "flow.hint.tier_escalate": {
        "zh": "当前 %(tier)s 档位改动面偏大（%(count)d 个文件 / %(modules)d 个模块，文件阈值 %(limit)d），请评估是否升级 full",
        "en": "Current %(tier)s tier change is large (%(count)d files / %(modules)d modules, file limit %(limit)d); consider upgrading to full"},
    "flow.hint.headings": {"zh": "任务文档缺少必需标题：%(missing)s",
                           "en": "The task document lacks required headings: %(missing)s"},
    "flow.hint.index": {"zh": "任务文档还没登记到索引",
                        "en": "The task document is not registered in the index"},
    "flow.hint.in_progress": {"zh": "「正在执行」没有指向任务 %(number)d",
                              "en": "\"In progress\" does not point at task %(number)d"},
    "flow.hint.no_git": {"zh": "没有 git 基线：模块与测试记录检查降级",
                         "en": "No git baseline: module and test-record checks degrade"},
    "flow.hint.no_modules": {"zh": "尚未配置 flow.modules，模块设计检查跳过",
                             "en": "flow.modules is empty; module design checks are skipped"},
    "flow.hint.module_design": {"zh": "模块 %(name)s 的详细设计不存在",
                                "en": "The detailed design for module %(name)s is missing"},
    "flow.hint.module_log": {"zh": "模块 %(name)s 的修改日志没有 %(date)s 之后的条目",
                             "en": "The change log for module %(name)s has no entry on or after %(date)s"},
    "flow.hint.test_design": {"zh": "测试设计的模块索引没有 %(name)s",
                              "en": "The test design's module index does not list %(name)s"},
    "flow.hint.unmapped": {"zh": "有 %(count)d 个改动路径没有模块映射",
                           "en": "%(count)d changed path(s) have no module mapping"},
    "flow.hint.case_log": {"zh": "用例执行记录没有 %(date)s 之后的执行行",
                           "en": "The case-execution record has no row dated %(date)s or later"},
    "flow.hint.test_log": {"zh": "测试日志没有 %(date)s 之后的记录",
                           "en": "The test log has no entry dated %(date)s or later"},
    "flow.hint.report": {"zh": "测试报告还没有本任务的阶段报告",
                         "en": "The test report has no phase report for this task"},
    "flow.hint.trace_requirement": {"zh": "追溯的需求文档不存在",
                                    "en": "The traced requirement document does not exist"},
    "flow.hint.trace_design": {"zh": "追溯的详细设计不存在",
                               "en": "The traced detailed design does not exist"},
    "flow.hint.trace_test_case": {"zh": "追溯的用例文档不存在",
                                  "en": "The traced test-case document does not exist"},
    "flow.hint.trace_review": {"zh": "追溯的代码审核记录不存在",
                               "en": "The traced code-review record does not exist"},
    "flow.hint.trace_plan": {"zh": "追溯的计划文档不存在",
                             "en": "The traced plan document does not exist"},
    "flow.hint.duplicate_task": {"zh": "任务导航表里编号 %(numbers)s 重复，已保留第一行",
                                 "en": "Task number(s) %(numbers)s are duplicated; the first row was kept"},
    "flow.hint.completed": {"zh": "「已执行」顶部不是任务 %(number)d 的条目",
                            "en": "The top \"Completed\" entry is not task %(number)d"},
    "install.python.too_old": {
        "zh": "需要 Python 3.8 或更高版本（当前 %(major)d.%(minor)d）",
        "en": "Python 3.8 or newer is required (current %(major)d.%(minor)d)"},
    "install.err.manifest_not_object": {
        "zh": "套件清单格式不正确：顶层不是对象",
        "en": "Invalid kit manifest: the top level is not an object"},
    "install.err.manifest_hooks_type": {
        "zh": "套件清单里的 hooks 不是对象",
        "en": "The kit manifest's hooks is not an object"},
    "install.err.manifest_hooks_enabled_type": {
        "zh": "套件清单里的 hooks.enabled 不是布尔值：%(value)r",
        "en": "The kit manifest's hooks.enabled is not a boolean: %(value)r"},
    "install.err.manifest_hooks_settings_type": {
        "zh": "套件清单里的 hooks.settings 不是 project / local：%(value)r",
        "en": "The kit manifest's hooks.settings is not project / local: %(value)r"},
    "install.err.manifest_hooks_python_cmd_type": {
        "zh": "套件清单里的 hooks.python_cmd 不是字符串：%(value)r",
        "en": "The kit manifest's hooks.python_cmd is not a string: %(value)r"},
    "install.err.manifest_hooks_python_cmd_empty": {
        "zh": "套件清单里的 hooks.python_cmd 不能为空",
        "en": "The kit manifest's hooks.python_cmd must not be empty"},
    "install.err.manifest_docs_root_type": {
        "zh": "套件清单里的 docs_root 不是字符串",
        "en": "The kit manifest's docs_root is not a string"},
    "install.err.manifest_language": {
        "zh": "套件清单里的 language 不是支持的语言：%(value)r",
        "en": "The kit manifest's language is not supported: %(value)r"},
    "install.err.unknown_language": {
        "zh": "不认识的语言：%(value)s（可选：%(names)s）",
        "en": "Unknown language: %(value)s (available: %(names)s)"},
    "install.err.docs_root_recorded_mismatch": {
        "zh": "文档根与上次安装记录的不一致：%(docs_root)s ≠ %(recorded)s",
        "en": "The documents root differs from the last install record: "
              "%(docs_root)s != %(recorded)s"},
    "install.err.manifest_presets_type": {
        "zh": "套件清单里的 presets 不是列表",
        "en": "The kit manifest's presets is not a list"},
    "install.err.unknown_preset": {
        "zh": "不认识的预设：%(name)s（可选：%(names)s 或 none）",
        "en": "Unknown preset: %(name)s (available: %(names)s, or none)"},
    "install.err.bad_preset": {
        "zh": "预设不在支持范围内：%(value)s（可选：%(names)s）",
        "en": "Preset is not supported: %(value)s (available: %(names)s)"},
    "install.err.python_cmd_empty": {
        "zh": "--python-cmd 不能为空；要用壳形式请给 auto",
        "en": "--python-cmd must not be empty; pass auto to use the shell form"},
    "install.err.docs_root_invalid": {
        "zh": "文档根不是合法的相对路径：%(value)r",
        "en": "The documents root is not a valid relative path: %(value)r"},
    "install.err.block_markers": {
        "zh": "受管块标记不完整或重复（有开始标记没有结束标记，或块内重复出现开始标记），"
              "请手工修复或删除整块：%(path)s",
        "en": "A managed block has incomplete or duplicated markers (a start without an end, "
              "or a repeated start); fix or remove the whole block by hand: %(path)s"},
    "install.err.read_file": {
        "zh": "无法读取文件 %(path)s：%(error)s",
        "en": "Cannot read file %(path)s: %(error)s"},
    "install.err.not_utf8": {
        "zh": "文件不是 UTF-8 编码：%(path)s（%(error)s）",
        "en": "File is not UTF-8: %(path)s (%(error)s)"},
    "install.err.symlink_outside": {
        "zh": "写入路径经符号链接落在目标目录之外：%(path)s",
        "en": "The write path escapes the target directory through a symlink: %(path)s"},
    "install.err.target_missing": {
        "zh": "目标目录不存在：%(target)s",
        "en": "Target directory does not exist: %(target)s"},
    "install.err.kit_incomplete": {
        "zh": "套件不完整，缺少：\n%(files)s",
        "en": "The kit is incomplete; missing:\n%(files)s"},
    "install.err.foreign_install": {
        "zh": "目标里已经有 tools/doc_kit 或 doc-* skills，但不是本套件装的（没有清单）",
        "en": "The target already has tools/doc_kit or doc-* skills, but not from this kit "
              "(no manifest)"},
    "install.err.config_bad_json": {
        "zh": "配置文件 %(path)s 不是 JSON：%(error)s",
        "en": "Config file %(path)s is not JSON: %(error)s"},
    "install.err.config_not_object": {
        "zh": "配置文件 %(path)s 的顶层不是 JSON 对象，而是 %(type)s",
        "en": "The top level of config file %(path)s is not a JSON object but %(type)s"},
    "install.err.config_docs_root_invalid": {
        "zh": "文档根在现有配置 %(path)s 里必须是非空字符串：%(value)r",
        "en": "docs_root in the existing config %(path)s must be a non-empty string: %(value)r"},
    "install.err.docs_root_config_mismatch": {
        "zh": "文档根与现有配置的不一致：命令行 %(cli)s，配置 %(config)s",
        "en": "The documents root differs from the existing config: command line %(cli)s, "
              "config %(config)s"},
    "install.err.skeleton_outside": {
        "zh": "文档根 %(docs)s 会把骨架写到目标目录之外：%(rel)s",
        "en": "Documents root %(docs)s would write a skeleton outside the target: %(rel)s"},
    "install.err.symbols_bad_json": {
        "zh": "符号表 %(path)s 不是 JSON：%(error)s",
        "en": "Symbol table %(path)s is not JSON: %(error)s"},
    "install.err.symbols_not_object": {
        "zh": "符号表 %(path)s 的顶层不是 JSON 对象，而是 %(type)s",
        "en": "The top level of symbol table %(path)s is not a JSON object but %(type)s"},
    "install.err.manifest_read_failed": {
        "zh": "套件清单 %(path)s 读取失败：%(error)s",
        "en": "Cannot read kit manifest %(path)s: %(error)s"},
    "install.err.manifest_bad_json": {
        "zh": "套件清单 %(path)s 不是 JSON：%(error)s",
        "en": "Kit manifest %(path)s is not JSON: %(error)s"},
    "install.err.manifest_not_object_at": {
        "zh": "套件清单 %(path)s 的顶层不是 JSON 对象，而是 %(type)s",
        "en": "The top level of kit manifest %(path)s is not a JSON object but %(type)s"},
    "install.err.manifest_files_type": {
        "zh": "套件清单 %(path)s 的 files 不是 JSON 对象",
        "en": "The kit manifest %(path)s's files is not a JSON object"},
    "install.err.manifest_path_type": {
        "zh": "套件清单里的路径不是非空字符串：%(value)r",
        "en": "A kit manifest path is not a non-empty string: %(value)r"},
    "install.err.manifest_path_not_relative": {
        "zh": "套件清单里的路径不是目标目录内的相对路径：%(value)r",
        "en": "A kit manifest path is not relative to the target: %(value)r"},
    "install.err.manifest_path_segments": {
        "zh": "套件清单里的路径含空段或 ..：%(value)r",
        "en": "A kit manifest path contains an empty segment or ..: %(value)r"},
    "install.err.manifest_path_outside": {
        "zh": "套件清单里的路径落在目标目录之外：%(value)r",
        "en": "A kit manifest path falls outside the target directory: %(value)r"},
    "install.err.manifest_path_symlink": {
        "zh": "套件清单里的路径经符号链接指向目标目录之外：%(value)r",
        "en": "A kit manifest path points outside the target through a symlink: %(value)r"},
    "install.err.settings_not_file": {
        "zh": "设置文件 %(path)s 不是普通文件",
        "en": "Settings file %(path)s is not a regular file"},
    "install.err.settings_read_failed": {
        "zh": "设置文件 %(path)s 读取失败：%(error)s",
        "en": "Cannot read settings file %(path)s: %(error)s"},
    "install.err.settings_not_object": {
        "zh": "设置文件 %(path)s 的顶层不是 JSON 对象，而是 %(type)s",
        "en": "The top level of settings file %(path)s is not a JSON object but %(type)s"},
    "install.err.settings_bad_json": {
        "zh": "设置文件 %(path)s 不是严格 JSON：%(error)s",
        "en": "Settings file %(path)s is not strict JSON: %(error)s"},
    "install.err.settings_hooks_type": {
        "zh": "设置文件的 hooks 不是 JSON 对象，无法合并钩子",
        "en": "The settings file's hooks is not a JSON object; cannot merge hooks"},
    "install.msg.dry_run": {
        "zh": "计划（没有写入任何文件）：",
        "en": "Plan (nothing was written):"},
    "install.msg.installed": {
        "zh": "doc-kit %(version)s 已安装到 %(target)s",
        "en": "doc-kit %(version)s installed into %(target)s"},
    "install.msg.summary": {
        "zh": "新增 %(add)d / 替换 %(replace)d / 保留（项目改过）%(keep)d / 跳过 %(skip)d",
        "en": "%(add)d added / %(replace)d replaced / %(keep)d kept (project-modified) / "
              "%(skip)d skipped"},
    "install.msg.settings": {
        "zh": "文档根：%(docs)s；预设：%(presets)s；钩子：%(hooks)s（%(settings)s，%(form)s）",
        "en": "Documents root: %(docs)s; presets: %(presets)s; hooks: %(hooks)s "
              "(%(settings)s, %(form)s)"},
    "install.msg.hook_warning": {
        "zh": "警告：钩子在本机不会生效（%(message)s）。",
        "en": "Warning: the hooks will not work on this machine (%(message)s)."},
    "install.msg.hook_suggestion": {
        "zh": "      可以固定解释器再装一次：python3 install.py --target %(target)s "
              "--python-cmd \"%(python)s\"",
        "en": "      You can pin the interpreter and install again: python3 install.py "
              "--target %(target)s --python-cmd \"%(python)s\""},
    "install.msg.next_step": {
        "zh": "下一步：在目标项目里启动 claude，执行 /doc-kit-init",
        "en": "Next: start claude in the target project and run /doc-kit-init"},
    "install.msg.legacy_tasks": {
        "zh": "发现旧任务索引或 %(count)d 个旧任务文档；运行 `doc-kit flow task migrate-index` 查看迁移计划。",
        "en": "Found a legacy task index or %(count)d legacy task documents; run `doc-kit flow task migrate-index` to see the migration plan."},
    "install.msg.error": {"zh": "错误：%(error)s", "en": "Error: %(error)s"},
    "install.msg.setting_up": {
        "zh": "正在设置 doc-kit：%(target)s",
        "en": "Setting up doc-kit: %(target)s"},
    "install.msg.keeps_found": {
        "zh": "检测到 %(count)d 个套件文件被项目改过（默认保留）：",
        "en": "Found %(count)d kit file(s) modified by the project (kept by default):"},
    "install.msg.keeps_more": {"zh": "  - ……共 %(count)d 个", "en": "  - ... %(count)d total"},
    "install.ask.overwrite_all": {"zh": "全部覆盖？", "en": "Overwrite all?"},
    "install.ask.language": {
        "zh": "语言 / Language（zh 中文 / en English，回车默认 zh）：",
        "en": "Language (zh Chinese / en English, Enter for zh):"},
    "install.menu.language_title": {
        "zh": "请选择资产语言（↑/↓ 选择，Enter 确认，默认中文）：",
        "en": "Choose asset language (↑/↓ to select, Enter to confirm, default Chinese):"},
    "install.menu.lang.zh": {"zh": "中文", "en": "Chinese"},
    "install.menu.lang.en": {"zh": "English", "en": "English"},
    "install.menu.yes": {"zh": "是", "en": "Yes"},
    "install.menu.no": {"zh": "否", "en": "No"},
    "install.msg.backup": {
        "zh": "已备份：%(backup)s（原文件：%(original)s）",
        "en": "Backed up: %(backup)s (original: %(original)s)"},
    "install.deps.superpowers_installed": {
        "zh": "可选插件：已检测到 superpowers %(version)s；`/doc-kit-init` 会问你是否沿用它"
              "（brainstorming 等工作方式）。",
        "en": "Optional plugin: superpowers %(version)s detected; /doc-kit-init will ask whether "
              "to keep using it (e.g. brainstorming)"},
    "install.deps.superpowers_missing": {
        "zh": "可选插件：未检测到 superpowers。需要 brainstorming 等工作方式时，"
              "在 Claude Code 里执行 `/plugin install %(plugin)s`"
              "（命令行等价 `claude plugin install %(plugin)s`）。",
        "en": "Optional plugin: superpowers not detected. For brainstorming and similar "
              "workflows run `/plugin install %(plugin)s` in Claude Code "
              "(or `claude plugin install %(plugin)s`)"},
    "install.deps.codegraph_installed": {
        "zh": "可选工具：已检测到 CodeGraph CLI；需要索引时在项目里运行 `codegraph init`。",
        "en": "Optional tool: CodeGraph CLI detected; run `codegraph init` in the project "
              "when you need an index"},
    "install.deps.codegraph_missing": {
        "zh": "可选工具：未检测到 CodeGraph CLI。需要语义代码索引时执行 "
              "`npm install -g %(package)s`，再在项目里运行 `codegraph init`。",
        "en": "Optional tool: CodeGraph CLI not detected. For a semantic code index run "
              "`npm install -g %(package)s`, then `codegraph init` in the project"},
    "install.deps.superpowers_prompt": {
        "zh": "未安装 superpowers。现在安装吗？",
        "en": "superpowers is not installed. Install it now?"},
    "install.deps.codegraph_prompt": {
        "zh": "未检测到 CodeGraph CLI（可选的语义代码索引）。现在安装吗？",
        "en": "CodeGraph CLI was not detected (optional semantic index). Install it now?"},
    "install.deps.restart": {
        "zh": "重启 claude 后新插件才生效。",
        "en": "Restart claude for the new plugin to take effect."},
    "install.deps.codegraph_ready": {
        "zh": "装好后在项目里运行 `codegraph init` 建立索引。",
        "en": "Then run `codegraph init` in the project to build the index"},
    "install.deps.installing": {
        "zh": "正在安装 %(label)s……",
        "en": "Installing %(label)s..."},
    "install.deps.command_missing": {
        "zh": "没有找到 %(command)s 命令，无法自动安装；请手动安装。",
        "en": "Command %(command)s was not found; install it manually"},
    "install.deps.install_failed": {
        "zh": "自动安装失败：%(error)s",
        "en": "Automatic install failed: %(error)s"},
    "install.deps.install_failed_code": {
        "zh": "自动安装失败（退出码 %(code)d）：%(output)s",
        "en": "Automatic install failed (exit code %(code)d): %(output)s"},
    "install.deps.installed": {"zh": "%(label)s 已安装", "en": "%(label)s installed"},
    "install.shell.no_git_bash": {
        "zh": "没有找到 Git Bash：请安装 Git for Windows，把 CLAUDE_CODE_GIT_BASH_PATH "
              "设成 bash.exe 的完整路径，或把它的目录加进 PATH",
        "en": "Git Bash was not found: install Git for Windows, set CLAUDE_CODE_GIT_BASH_PATH "
              "to bash.exe, or add its directory to PATH"},
    "install.shell.no_sh": {
        "zh": "没有找到 sh：请确认系统里有 /bin/sh，或把 sh 所在的目录加进 PATH",
        "en": "sh was not found: make sure /bin/sh exists or add its directory to PATH"},
    "install.selftest.timeout": {
        "zh": "超过 %(seconds)g 秒没有返回",
        "en": "No response after %(seconds)g seconds"},
    "install.selftest.start_failed": {
        "zh": "启动失败：%(error)s",
        "en": "Failed to start: %(error)s"},
    "install.selftest.no_output": {
        "zh": "没有任何输出（钩子命令没走到脚本：解释器都跑不起来？）",
        "en": "No output (the hook command never reached the script: can any interpreter run?)"},
    "install.selftest.exit_code": {
        "zh": "退出码 %(code)d：%(output)s",
        "en": "Exit code %(code)d: %(output)s"},
    "install.uninstall.summary": {
        "zh": "删除 %(delete)d / 保留（项目改过）%(keep)d / 跳过 %(skip)d",
        "en": "%(delete)d deleted / %(keep)d kept (project-modified) / %(skip)d skipped"},
    "install.uninstall.kept": {
        "zh": "已保留：文档骨架、AGENTS.md 的项目约定区正文、CLAUDE.md 的项目补充区、记忆文件",
        "en": "Kept: document skeletons, AGENTS.md conventions, the CLAUDE.md project section, "
              "and memory files"},
    "install.uninstall.warn_out_of_scope": {
        "zh": "警告：清单里的 %(rel)s 不在卸载范围（只删 tools/doc_kit/ 与 "
              ".claude/skills/<名>/SKILL.md），已保留",
        "en": "Warning: %(rel)s from the manifest is out of uninstall scope (only "
              "tools/doc_kit/ and .claude/skills/<name>/SKILL.md are removed); kept"},
    "install.err.uninstall_dry_run": {
        "zh": "--uninstall 不支持 --dry-run",
        "en": "--uninstall does not support --dry-run"},
    "install.err.no_manifest": {
        "zh": "目标目录里没有套件清单，无法卸载：%(target)s",
        "en": "No kit manifest in the target; cannot uninstall: %(target)s"},
    "install.level.ok": {"zh": "正常", "en": "ok"},
    "install.level.warning": {"zh": "警告", "en": "warning"},
    "install.level.error": {"zh": "错误", "en": "error"},
    "install.status.title_help": {"zh": "只读摘要：版本、文档根、语言、钩子与遗留文件",
                                   "en": "Read-only summary: version, docs root, language, hooks and leftovers"},
    "install.doctor.title_help": {"zh": "只读诊断：逐项检查安装是否健康",
                                   "en": "Read-only diagnosis: check the installation item by item"},
    "install.status.title": {"zh": "doc-kit %(version)s", "en": "doc-kit %(version)s"},
    "install.status.docs_root": {"zh": "文档根：%(value)s", "en": "Documents root: %(value)s"},
    "install.status.language": {"zh": "语言：%(value)s", "en": "Language: %(value)s"},
    "install.status.hooks": {"zh": "钩子：%(state)s（%(settings)s）",
                             "en": "Hooks: %(state)s (%(settings)s)"},
    "install.status.on": {"zh": "开", "en": "on"},
    "install.status.off": {"zh": "关", "en": "off"},
    "install.status.installed_at": {"zh": "安装时间：%(value)s", "en": "Installed at: %(value)s"},
    "install.status.leftovers": {"zh": "遗留文件：%(count)d", "en": "Leftover files: %(count)d"},
    "install.status.modified": {"zh": "被项目改过：%(count)d", "en": "Modified by project: %(count)d"},
    "install.status.no_manifest": {"zh": "目标目录里没有套件清单：%(target)s",
                                   "en": "No kit manifest in the target: %(target)s"},
    "install.doctor.item": {"zh": "[%(level)s] %(detail)s", "en": "[%(level)s] %(detail)s"},
    "install.doctor.summary": {
        "zh": "汇总：%(ok)d 正常 / %(warning)d 警告 / %(error)d 错误",
        "en": "Summary: %(ok)d ok / %(warning)d warning / %(error)d error"},
    "install.doctor.python": {"zh": "Python %(version)s", "en": "Python %(version)s"},
    "install.doctor.source_missing": {
        "zh": "套件源不完整，缺少：%(files)s",
        "en": "Kit source is incomplete; missing: %(files)s"},
    "install.doctor.source_absent": {
        "zh": "没有可用的套件源；跳过源完整性检查",
        "en": "No kit source available; skipping the source-completeness check"},
    "install.doctor.source_ok": {"zh": "套件源完整", "en": "Kit source is complete"},
    "install.doctor.modified_ok": {
        "zh": "被项目改过的套件文件：%(count)d 个（正常，升级时保留）",
        "en": "%(count)d kit file(s) modified by the project (normal; kept on upgrade)"},
    "install.doctor.file_modified": {
        "zh": "被项目改过的套件文件：%(count)d 个（正常，升级时保留）",
        "en": "%(count)d kit file(s) modified by the project (normal; kept on upgrade)"},
    "install.doctor.manifest_ok": {"zh": "套件清单可读", "en": "Kit manifest is readable"},
    "install.doctor.manifest_failed": {"zh": "套件清单不可用：%(error)s",
                                       "en": "Kit manifest is unusable: %(error)s"},
    "install.doctor.hash_bad": {
        "zh": "清单里有 %(count)d 个非法哈希（按未登记处理）",
        "en": "The manifest has %(count)d invalid hash value(s) (treated as unregistered)"},
    "install.doctor.file_missing": {
        "zh": "清单登记的文件不存在：%(count)d 个（例如 %(example)s）",
        "en": "%(count)d manifest file(s) are missing (e.g. %(example)s)"},
    "install.doctor.config_ok": {"zh": "config.json 可读且与清单一致",
                                 "en": "config.json is readable and matches the manifest"},
    "install.doctor.config_failed": {"zh": "config.json 不可用：%(error)s",
                                     "en": "config.json is unusable: %(error)s"},
    "install.doctor.config_mismatch": {
        "zh": "config.json 与清单不一致：%(key)s 为 %(config)r，清单为 %(manifest)r",
        "en": "config.json disagrees with the manifest: %(key)s is %(config)r, "
              "manifest has %(manifest)r"},
    "install.doctor.hooks_ok": {"zh": "钩子条目齐全且 selftest 通过",
                                "en": "Hook entries are present and selftest passes"},
    "install.doctor.hooks_missing": {
        "zh": "设置文件缺少 %(count)d 个钩子子命令（例如 %(example)s）",
        "en": "The settings file is missing %(count)d hook subcommand(s) (e.g. %(example)s)"},
    "install.doctor.hooks_selftest": {"zh": "钩子 selftest 未通过：%(reason)s",
                                      "en": "Hook selftest failed: %(reason)s"},
    "install.doctor.skeleton_ok": {"zh": "文档骨架完整", "en": "Document skeletons are complete"},
    "install.doctor.skeleton_missing": {
        "zh": "缺少 %(count)d 份文档骨架（例如 %(example)s）；重跑安装器可补齐",
        "en": "%(count)d document skeleton(s) are missing (e.g. %(example)s); "
              "rerun the installer to add them"},
    "install.doctor.version_ok": {"zh": "版本一致：%(version)s", "en": "Versions agree: %(version)s"},
    "install.doctor.version_mismatch": {
        "zh": "版本不一致：清单 %(manifest)s，套件源 %(source)s；运行 doc-kit upgrade",
        "en": "Version mismatch: manifest %(manifest)s, kit source %(source)s; "
              "run doc-kit upgrade"},
    "install.err.json_needs_dry_run": {
        "zh": "--json 只能与 --dry-run 一起使用",
        "en": "--json can only be used together with --dry-run"},
    "hooks.session_start.first": {
        "zh": "[doc-kit] 恢复工作时先读进度记忆的「正在执行」：%(path)s",
        "en": "[doc-kit] When resuming, read the progress memory's \"In progress\" first: %(path)s"},
    "hooks.session_start.pointer": {
        "zh": "[doc-kit] 用户设定：%(memory)s「%(chapter)s」；当前任务：%(task)s",
        "en": "[doc-kit] User settings: %(memory)s \"%(chapter)s\"; current task: %(task)s"},
    "hooks.session_start.no_task": {"zh": "见进度记忆", "en": "see the progress memory"},
    "hooks.session_start.experience": {
        "zh": "[doc-kit] 经验：先读「%(first)s」，再深入「%(deep)s」（见 %(path)s）",
        "en": "[doc-kit] Experience: read \"%(first)s\" first, then \"%(deep)s\" (see %(path)s)"},
    "hooks.temp_reminder": {
        "zh": "[doc-kit] 本轮按临时任务处理：不更新进度记忆",
        "en": "[doc-kit] This turn is treated as a temporary task: the progress memory is not updated"},
    "hooks.context_reminder": {
        "zh": "[doc-kit] 用户提到上下文不足：先停下其他操作，把当前进度完整写入 %(path)s 的「正在执行」"
              "（当前任务、已完成与未完成步骤、待用户决策项、关注文件），写完再结束本轮",
        "en": "[doc-kit] The user says the context is running out: stop other work and write the "
              "current progress into \"In progress\" of %(path)s (current task, done and pending "
              "steps, decisions waiting for the user, files in focus), then end this turn"},
    "hooks.post_tool_prefix": {
        "zh": "[doc-kit] 文档自检发现问题，修掉后继续：\n",
        "en": "[doc-kit] The document self-check found problems; fix them before continuing:\n"},
    "hooks.new_doc_reminder": {
        "zh": "新文档还没登记到索引，请在 index.md（或所在目录的索引）加链接后继续",
        "en": "The new document is not linked from an index yet; add a link in index.md "
              "(or the index of its directory) before continuing"},
    "hooks.no_open_turns": {
        "zh": "[doc-kit] 当前没有开放的轮次",
        "en": "[doc-kit] There are no open turns"},
    "hooks.skip_once": {
        "zh": "[doc-kit] 已对 %(count)d 个开放轮次跳过进度守卫",
        "en": "[doc-kit] Skipped the progress guard for %(count)d open turn(s)"},
    "hooks.guard_on": {
        "zh": "[doc-kit] 已对 %(count)d 个开放轮次恢复进度守卫",
        "en": "[doc-kit] Re-enabled the progress guard for %(count)d open turn(s)"},
    "hooks.stop.header": {
        "zh": "[doc-kit] 本轮改了 %(count)d 个文件，还没有同步到进度记忆：",
        "en": "[doc-kit] This turn changed %(count)d file(s) that are not yet synced to the "
              "progress memory:"},
    "hooks.stop.more": {
        "zh": "  …（等 %(count)d 个）",
        "en": "  ... (%(count)d more)"},
    "hooks.stop.instructions": {
        "zh": "收尾前把本轮进展写入进度记忆：重写「正在执行」，在「已执行」顶部新增一条（可用 /doc-kit-sync）。",
        "en": "Before finishing, write this turn's progress into the progress memory: rewrite "
              "\"In progress\" and add an entry at the top of \"Completed\" (/doc-kit-sync can do it)."},
    "hooks.stop.flow_gaps": {
        "zh": "产物检查还有 %(count)d 个缺口：\n%(items)s",
        "en": "Artifact checks still have %(count)d gap(s):\n%(items)s"},
    "hooks.stop.temp_hint": {
        "zh": "用户已说明这是临时任务 → 执行 `%(python)s %(script)s skip-once` 后即可结束。",
        "en": "The user said this is a temporary task -> run `%(python)s %(script)s skip-once` "
              "to finish."},
    "hooks.stop.max_blocks": {
        "zh": "本轮有 %(count)d 个文件的改动没有同步到进度记忆",
        "en": "%(count)d file(s) changed this turn were not synced to the progress memory"},
    "hooks.pre_compact.paths": {
        "zh": "记忆文件：%(draft)s、%(progress)s、%(memory)s",
        "en": "Memory files: %(draft)s, %(progress)s, %(memory)s"},
    "hooks.python_cmd_required": {
        "zh": "python_cmd 不能为空；要使用 shell form 请传 None",
        "en": "python_cmd must not be empty; pass None to use the shell form"},
    "hooks.cli.usage": {
        "zh": "用法：python3 doc_hooks.py <子命令>；子命令：%(commands)s",
        "en": "Usage: python3 doc_hooks.py <subcommand>; subcommands: %(commands)s"},
    "lint.report.summary": {
        "zh": "汇总：%(errors)d error，%(warnings)d warning，%(suppressed)d 条被基线抑制",
        "en": "Summary: %(errors)d error, %(warnings)d warning, %(suppressed)d suppressed by baseline"},
}



def t(key: str, language: str = DEFAULT_LANGUAGE, **kwargs) -> str:
    """按语言取一条消息，并用命名参数渲染。

    参数：key      —— 消息键；不存在时抛 KeyError（不能静默返回空串）
    参数：language —— 语言代码；不在 LANGUAGES 里时回落 DEFAULT_LANGUAGE
    参数：kwargs   —— 模板的命名参数，对应 `%(name)s`
    返回：str，渲染后的消息；没有 kwargs 时返回模板原文
    """
    values = MESSAGES[key]
    if language not in LANGUAGES:
        language = DEFAULT_LANGUAGE
    template = values[language]
    try:
        return template % kwargs if kwargs else template
    except (KeyError, TypeError) as exc:
        # 把消息键带进错误里：调用点参数与模板不一致时，报错直接指向要改的那条。
        raise KeyError("%s: %s" % (key, exc)) from exc
