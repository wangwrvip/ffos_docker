"""doc-kit 检查脚本的共用小工具。

职责：默认配置与读配置、文档根定位、路径归一化、排除项匹配、容错读文本、
文档发现（未排除的 .md 清单）、骨架文件清单。`doc_lint.py`、`doc_symbols.py`
以及后面的钩子与安装器都从这里取这些能力，避免各写一份、行为走样。

用法：脚本自己把 `tools/doc_kit/` 加进 `sys.path` 后 `import doc_common`；
测试由 `tests/kitpath.py` 完成同样的路径设置：

    import doc_common
    cfg = doc_common.load_config(project_root)      # 已合并默认值的配置字典
    root = doc_common.docs_root(project_root, cfg)  # 文档根的绝对路径
    for path in doc_common.iter_md_files(root, cfg): # 未排除的 .md，已排序
        text = doc_common.read_text(path)            # 去 BOM、CRLF→LF；解不出为 None

本模块是库：不解析命令行、不写文件、不设置退出码。退出码 0（没有 error）/
1（有 error）/ 2（用法或配置错误）由调用它的脚本按设计 5.6 的约定决定。
"""
from __future__ import annotations

import copy
import json
import os
import re
import sys
from functools import lru_cache
from types import MappingProxyType

from messages import t  # 双语消息目录；doc_common 只通过 t() 产出用户可见文案

KIT_NAME = "doc-kit"  # 套件名，写进 AGENTS.md、配置与钩子提示
LANGUAGES = ("zh", "en")  # 支持的语言代码；profile() 用它校验入参
DEFAULT_LANGUAGE = "zh"  # 未指定语言时使用的剖面（中文行为保持不变）
DEFAULT_DOCS_ROOT = "docs/开发文档"  # 文档根相对项目根的默认位置
TOOL_DIR = "tools/doc_kit"  # 套件脚本在项目里的安装目录（相对项目根）
CONFIG_FILE = "tools/doc_kit/config.json"  # 配置文件相对项目根的默认路径
BASELINE_FILE = "tools/doc_kit/lint_baseline.json"  # 存量基线相对项目根的路径
# 内置排除项：相对文档根的通配模式。模板文件另由 TEMPLATE_PREFIX 判断。
BUILTIN_EXCLUDES = ("**/res/**", "**/证据/**", "资料/**", "**/草稿本.md")
TEMPLATE_PREFIX = "_模板"  # 文件名以它开头的是模板，不算文档
ALLOWED_RULE_LEVELS = ("error", "warning", "off")  # 配置里 rules 可用的级别
# limits 里已知的、取值必须是正整数的键；未知键不做校验，原样合并进配置。
_KNOWN_LIMIT_KEYS = ("index_line_chars", "index_file_chars", "progress_entries",
                     "progress_entry_lines", "memory_total_lines", "memory_chapter_lines",
                     "task_archive_days", "task_archive_keep", "progress_archive_keep")

# 默认配置（设计 5.10 逐字照抄）。load_config 每次都在这份值上合并用户的配置，
# 所以这里绝不能被原地修改。
DEFAULT_CONFIG = {
    "version": 1,
    "language": "zh",  # 语言剖面：zh / en；缺失时按 zh 处理
    "docs_root": "docs/开发文档",
    "rules": {},
    "limits": {
        "index_line_chars": 200,
        "index_file_chars": 20000,
        "progress_entries": 100,
        "progress_entry_lines": 60,
        "memory_total_lines": 2000,
        "memory_chapter_lines": 400,
        # 归档阈值：任务索引按完成天数和主表条数归档，进度记忆按主文件保留条数归档。
        "task_archive_days": 90,
        "task_archive_keep": 100,
        "progress_archive_keep": 30,
    },
    "memory_keywords": ["判据", "反例", "再评估", "触发条件", "适用条件", "前提", "否则", "依据"],
    "exclude": [],
    "guard": {
        "scope": "code",
        "ignore": ["docs/开发文档/**", "tools/doc_kit/**", ".claude/**"],
        "max_blocks": 1,
        "temp_keywords": ["临时任务", "不记进度"],
        "temp_idle_seconds": 900,
        "context_keywords": ["上下文不足", "上下文不够", "上下文快满", "上下文要溢出"],
    },
    "hooks": {"enabled": True},
    # flow 段：doc-kit flow 的产物检查配置。默认不映射任何模块，老项目升级后
    # 不会因为缺配置而多出错误；test_paths 决定「改过测试文件」的判定口径。
    "flow": {
        "modules": [],
        "test_paths": ["tests/**", "test/**", "**/test_*.py", "**/*_test.py"],
        "require_report": False,
        "strict": False,
        # 追溯链检查的默认级别：warning 只提醒，error 影响退出码。
        # --strict 仍会把全部 warning 升级为 error。
        "trace_level": "warning",
        # 非 full 档位改动文件数超过该值时，flow check 给出升级提示。
        "escalate_files": 6,
    },
    "pre_compact_text": (
        "[doc-kit] 写压缩摘要时逐项保留：当前任务的编号与名称；三个记忆文件的路径（见下一行）；"
        "已完成与未完成的步骤；待用户决策的问题（保留用户原话）；已跑过的验证命令与结果；"
        "用户在本会话里给出的设定与纠正。压缩后恢复工作时先读进度记忆的「正在执行」。"),
}

# 文档骨架（设计 5.4 的骨架树，含占位的 .gitkeep）。路径相对文档根，用 / 分隔。
SKELETON_FILES = (
    "index.md",
    "概要设计.md",
    "需求分析/index.md",
    "需求分析/_模板_需求卡.md",
    "记忆/经验记忆.md",
    "记忆/进度记忆.md",
    "记忆/草稿本.md",
    "详细设计/_模板_模块README.md",
    "详细设计/测试设计/README.md",
    "详细设计/测试设计/用例/_模板_模块用例.md",
    "代码检查/index.md",
    "代码检查/src/_模板_代码检查.md",
    "任务列表/index.md",
    "任务列表/tasks/.gitkeep",
    "任务列表/res/.gitkeep",
    "错误修正/index.md",
    "错误修正/list/.gitkeep",
    "错误修正/res/.gitkeep",
    "规范/文档审核.md",
    "规范/代码规范.md",
    "测试记录/README.md",
    "测试记录/测试日志.md",
    "测试记录/用例执行记录.md",
    "测试记录/缺陷与异常.md",
    "测试记录/测试报告.md",
    "测试记录/证据/.gitkeep",
    "资料/.gitkeep",
)

# 中文语言剖面：规则、钩子与安装器共用的全部语言相关取值。路径、章节名与
# 正则必须与迁移前的常量逐字一致（测试逐项钉住）；默认关键词引用
# DEFAULT_CONFIG，避免同一份文案出现两处来源。
_ZH_PROFILE = {
    "docs_root": DEFAULT_DOCS_ROOT,            # 文档根（相对项目根）
    "skeleton_files": SKELETON_FILES,          # 27 项骨架（含 .gitkeep 占位）
    "builtin_excludes": BUILTIN_EXCLUDES,      # 不算文档的内置排除项
    "template_prefix": TEMPLATE_PREFIX,        # 模板文件名前缀
    "memory_experience": "记忆/经验记忆.md",    # 经验记忆（相对文档根）
    "memory_progress": "记忆/进度记忆.md",      # 进度记忆（相对文档根）
    "memory_scratch": "记忆/草稿本.md",          # 草稿本（相对文档根）
    "d01_globs": ("概要设计.md", "详细设计/**", "规范/*.md",
                  "代码检查/src/**", "任务列表/tasks/**", "错误修正/list/**"),
    "check_doc_glob": "代码检查/src/**",        # C01 / C02 的检查范围
    "check_index": "代码检查/index.md",          # 检查文档索引（预设规则填入处）
    # 缺失即 error 的骨架文档；其余骨架文档缺失只报 warning
    "required_skeleton": ("index.md", "记忆/经验记忆.md", "记忆/进度记忆.md"),
    "experience_chapters": ("使用说明", "目录索引", "主题路由表", "用户设定"),
    "progress_chapters": ("正在执行", "计划执行", "已执行"),
    "memory_entry_re": re.compile(r"^- (\d{4}-\d{2}-\d{2})："),
    # 三条进度条目正则，顺序即匹配优先级：全角括号统一写法、半角括号统一
    # 写法、旧冒号写法；最后一个下标用于标记旧写法。
    "progress_entry_res": (
        re.compile(r"^-\s*(\d+)\s*（(\d{4}-\d{2}-\d{2})）"),
        re.compile(r"^-\s*(\d+)\s*\((\d{4}-\d{2}-\d{2})\)"),
        re.compile(r"^-\s*(\d+)：(\d{4}-\d{2}-\d{2})"),
    ),
    "index_title": "目录索引",                  # 经验记忆的目录索引章节
    "routing_title": "主题路由表",              # 经验记忆的主题路由表章节
    "decision_title": "决策项汇总",             # 检查文档的决策项汇总章节
    "completed_title": "已执行",                # 进度记忆的已执行章节
    "memory_keywords": tuple(DEFAULT_CONFIG["memory_keywords"]),
    "temp_keywords": tuple(DEFAULT_CONFIG["guard"]["temp_keywords"]),
    "context_keywords": tuple(DEFAULT_CONFIG["guard"]["context_keywords"]),
    "pre_compact_text": DEFAULT_CONFIG["pre_compact_text"],
    # flow 检查用的路径与章节名（相对文档根）。任务目录与文件后缀随语言变化：
    # 中文 `任务列表/tasks/<N>.<名称>任务.md`，英文 `tasks/list/<N>.<name>-task.md`。
    # 需求与测试用例是独立的文档类型：需求卡按 REQ 编号全局递增，用例按模块
    # 一份存放在测试设计目录下；两者的路径都从剖面取，规则里不写死中文。
    "requirement_dir": "需求分析",
    "requirement_index": "需求分析/index.md",
    "requirement_prefix": "REQ-",
    "test_case_dir": "详细设计/测试设计/用例",
    # 任务导航表的表头与「没有关联」的写法。flow 解析登记表时按这里的
    # 语义键取列名，不在规则里写死中文；英文项目用英文表头。
    "task_registry_headers": MappingProxyType({
        "number": "编号", "title": "标题", "requirement": "需求",
        "design": "设计", "test_case": "用例", "review": "审核",
        "module": "模块", "status": "状态", "tier": "档位", "plan": "文档",
    }),
    "bugfix_index": "错误修正/index.md",
    "bugfix_headings": ("问题描述", "解决方案", "实现内容", "测试验证方案", "测试验证结果"),
    "empty_link_cells": ("", "-", "—", "–", "无", "none", "n/a", "tbd"),
    "task_index": "任务列表/index.md",
    "task_archive_dir": "任务列表/归档",
    "task_history_index": "任务列表/历史索引.md",
    "task_completed_status": "已完成",
    "task_dir": "任务列表/tasks",
    "task_suffix": "任务.md",
    "task_headings": ("任务描述", "任务环境", "执行方案", "任务拆解", "完成定义", "测试方案"),
    "progress_archive_dir": "记忆/归档",
    "progress_archive_prefix": "进度记忆-",
    "module_change_log_title": "修改日志",
    "test_design": "详细设计/测试设计/README.md",
    "test_design_module_title": "模块索引",
    "test_case_log": "测试记录/用例执行记录.md",
    "test_log": "测试记录/测试日志.md",
    "test_report": "测试记录/测试报告.md",
    "test_report_section": "阶段报告",
}

# 英文语言剖面：路径与章节名逐字采用设计附录 A/B，关键词为附录冻结值。
# 中文的模板前缀判断、排除项与正则都不适用，这里给英文的等价取值。
_EN_PROFILE = {
    "docs_root": "docs",
    "skeleton_files": (
        "index.md",
        "overview-design.md",
        "requirements/index.md",
        "requirements/_template_requirement.md",
        "memory/experience.md",
        "memory/progress.md",
        "memory/scratchpad.md",
        "detailed-design/_template_module-README.md",
        "detailed-design/test-design/README.md",
        "detailed-design/test-design/cases/_template_module-cases.md",
        "code-review/index.md",
        "code-review/src/_template_code-review.md",
        "tasks/index.md",
        "tasks/list/.gitkeep",
        "tasks/res/.gitkeep",
        "bug-fixes/index.md",
        "bug-fixes/list/.gitkeep",
        "bug-fixes/res/.gitkeep",
        "standards/doc-review.md",
        "standards/coding-standards.md",
        "test-records/README.md",
        "test-records/test-log.md",
        "test-records/case-execution.md",
        "test-records/defects.md",
        "test-records/report.md",
        "test-records/evidence/.gitkeep",
        "references/.gitkeep",
    ),
    "builtin_excludes": ("**/res/**", "**/evidence/**", "references/**",
                         "**/scratchpad.md"),
    "template_prefix": "_template",
    "memory_experience": "memory/experience.md",
    "memory_progress": "memory/progress.md",
    "memory_scratch": "memory/scratchpad.md",
    "d01_globs": ("overview-design.md", "detailed-design/**", "standards/*.md",
                  "code-review/src/**", "tasks/list/**", "bug-fixes/list/**"),
    "check_doc_glob": "code-review/src/**",
    "check_index": "code-review/index.md",
    "required_skeleton": ("index.md", "memory/experience.md", "memory/progress.md"),
    "experience_chapters": ("How to use", "Contents", "Topic routing", "User settings"),
    "progress_chapters": ("In progress", "Planned", "Completed"),
    "memory_entry_re": re.compile(r"^- (\d{4}-\d{2}-\d{2}):"),
    # 英文只有半角括号的统一写法；条目格式以 `- 5 (2026-12-10)` 为例。
    "progress_entry_res": (
        re.compile(r"^-\s*(\d+)\s*\((\d{4}-\d{2}-\d{2})\)"),
    ),
    "index_title": "Contents",
    "routing_title": "Topic routing",
    "decision_title": "Decision log",
    "completed_title": "Completed",
    "memory_keywords": ("criteria", "counterexample", "re-evaluate", "reassess"),
    "temp_keywords": ("temporary task", "one-off task", "quick task"),
    "context_keywords": ("context is running out", "context low", "compact soon"),
    "pre_compact_text": "Heads-up: the context is about to be compacted. "
                        "Write the current progress back to the progress memory first.",
    "requirement_dir": "requirements",
    "requirement_index": "requirements/index.md",
    "requirement_prefix": "REQ-",
    "test_case_dir": "detailed-design/test-design/cases",
    "task_registry_headers": MappingProxyType({
        "number": "ID", "title": "Title", "requirement": "Requirement",
        "design": "Design", "test_case": "Test case", "review": "Review",
        "module": "Module", "status": "Status", "tier": "Tier", "plan": "Document",
    }),
    "bugfix_index": "bug-fixes/index.md",
    "bugfix_headings": ("Description", "Fix", "Implementation", "Verification"),
    "empty_link_cells": ("", "-", "—", "–", "none", "n/a", "tbd"),
    "task_index": "tasks/index.md",
    "task_archive_dir": "tasks/archive",
    "task_history_index": "tasks/history-index.md",
    "task_completed_status": "Completed",
    "task_dir": "tasks/list",
    "task_suffix": "-task.md",
    "task_headings": ("Description", "Environment", "Plan", "Breakdown", "Definition of done"),
    "progress_archive_dir": "memory/archive",
    "progress_archive_prefix": "progress-",
    "module_change_log_title": "Change log",
    "test_design": "detailed-design/test-design/README.md",
    "test_design_module_title": "Module index",
    "test_case_log": "test-records/case-execution.md",
    "test_log": "test-records/test-log.md",
    "test_report": "test-records/report.md",
    "test_report_section": "Phase reports",
}

# 语言代码 -> 剖面。profile() 只从这里取，不在函数里写分支。
_PROFILES = {"zh": _ZH_PROFILE, "en": _EN_PROFILE}


def profile(language: str = DEFAULT_LANGUAGE) -> dict:
    """返回指定语言的语言剖面（浅拷贝）。

    剖面是一个普通字典，集中存放规则、钩子与安装器要用的全部语言相关取值：
    文档根、骨架路径、排除项、模板前缀、三个记忆文件、各类文档范围、章节名、
    条目正则、索引标题与默认关键词。中文剖面与迁移前的常量逐字一致；英文
    剖面按设计附录 A/B 冻结。返回值是浅拷贝，改顶层键不会污染模块内的剖面；
    嵌套的 `task_registry_headers` 用 `MappingProxyType` 包成只读映射，调用方
    同样不能原地修改。值本身都是字符串、元组、只读映射或已编译的正则，可以
    放心传阅。

    参数：language —— 语言代码，取 LANGUAGES 之一；默认 DEFAULT_LANGUAGE（zh）
    返回：dict，该语言的完整剖面，键集合在所有语言间相同
    抛出：ValueError —— language 不在 LANGUAGES 里
    """
    if language not in LANGUAGES:
        raise ValueError(t("common.profile.unknown_language", DEFAULT_LANGUAGE,
                           value=language, languages="、".join(LANGUAGES)))
    return dict(_PROFILES[language])


class ConfigError(Exception):
    """配置错误：文件读不出、不是 JSON、结构或级别非法。

    调用方（doc_lint.py / doc_symbols.py 的命令行）捕获后把消息写到 stderr，
    以退出码 2 结束；不要在库内部吞掉这类错误。
    """


def reconfigure_stdio() -> None:
    """把标准输出与标准错误尽量切成 UTF-8。

    Windows 控制台的默认代码页（如 cp1252）无法编码中文路径与提示，命令行
    脚本打印发现时会在 `print` 处抛 UnicodeEncodeError，退出码变成 1。
    不是真实文本流（被重定向到自定义对象）或不允许重配时保持原样。

    返回：None
    """
    for stream in (sys.stdout, sys.stderr):
        reconfigure = getattr(stream, "reconfigure", None)
        if reconfigure is not None:
            try:
                reconfigure(encoding="utf-8")
            except (OSError, ValueError):
                pass


def language_of(config: dict) -> str:
    """从配置里取语言代码；缺失或非法时回落到中文（zh）。

    兼容旧项目：0.4.0 及更早的配置里没有 language 键，必须按中文处理，
    不能因为读不到就报错或改行为。这里的回落只用于「读配置」，不用于
    校验用户输入——显式写在配置文件里的非法语言由 load_config 拒绝。

    参数：config —— 配置字典（可以是 None，按空配置处理）
    返回：str，LANGUAGES 之一；缺失或非法时恒为 DEFAULT_LANGUAGE（zh）
    """
    if not isinstance(config, dict):
        return DEFAULT_LANGUAGE
    language = config.get("language", DEFAULT_LANGUAGE)
    return language if language in LANGUAGES else DEFAULT_LANGUAGE


def skeleton_files(language: str = DEFAULT_LANGUAGE) -> tuple:
    """返回指定语言的文档骨架清单（相对文档根，含 .gitkeep 占位）。

    骨架清单属于语言剖面的一部分：中文是 0.4.0 的 24 条中文路径加 1.1.1 的
    需求分析与用例模板，英文是设计附录 B 的对应路径。调用方（安装器、lint 的
    S01、测试夹具）统一从这里取，不再自己写死中文路径。

    参数：language —— 语言代码，取 LANGUAGES 之一；默认 DEFAULT_LANGUAGE（zh）
    返回：tuple[str, ...]，该语言的骨架相对路径
    抛出：ValueError —— language 不在 LANGUAGES 里（由 profile 校验）
    """
    return profile(language)["skeleton_files"]


def default_config(language: str = DEFAULT_LANGUAGE) -> dict:
    """返回指定语言的默认配置深拷贝。

    每次调用都给新对象，调用方可以随意修改返回值而不影响后续调用，
    也保证 DEFAULT_CONFIG 永远保持出厂状态。语言相关的默认值（文档根、
    记忆关键词、钩子关键词、压缩提醒、守卫忽略范围）按剖面覆盖；中文的
    结果与迁移前的 DEFAULT_CONFIG 逐字一致。

    参数：language —— 语言代码，取 LANGUAGES 之一；默认 DEFAULT_LANGUAGE（zh）
    返回：dict，包含 version、language、docs_root、rules、limits、
          memory_keywords、exclude、guard、hooks、flow、pre_compact_text
    抛出：ValueError —— language 不在 LANGUAGES 里
    """
    prof = profile(language)
    config = copy.deepcopy(DEFAULT_CONFIG)
    config["language"] = language
    config["docs_root"] = prof["docs_root"]
    config["memory_keywords"] = list(prof["memory_keywords"])
    # 钩子按关键词识别临时任务与「上下文不足」；英文项目必须用英文关键词，
    # 否则提示永远不触发。列表形态与 existing 配置的写法保持一致。
    config["guard"]["temp_keywords"] = list(prof["temp_keywords"])
    config["guard"]["context_keywords"] = list(prof["context_keywords"])
    # 守卫默认忽略「文档根」下的改动；文档根随语言变化，这里同步推导，
    # 中文结果仍是 "docs/开发文档/**"。
    config["guard"]["ignore"] = [prof["docs_root"] + "/**", "tools/doc_kit/**", ".claude/**"]
    config["pre_compact_text"] = prof["pre_compact_text"]
    return config


def deep_merge(base: dict, override: dict) -> dict:
    """递归合并两份配置，返回新字典，不改动任何入参。

    规则：两边都是字典的键递归合并；列表与标量整体替换（不拼接）；
    override 里有、base 里没有的键直接加入。

    参数：base      —— 底稿（通常是默认配置）
    参数：override  —— 用户的配置
    返回：dict，合并结果
    """
    merged = copy.deepcopy(base)
    for key, value in override.items():
        if isinstance(value, dict) and isinstance(merged.get(key), dict):
            merged[key] = deep_merge(merged[key], value)
        else:
            merged[key] = copy.deepcopy(value)
    return merged


def load_config(project_root: str, config_file: str = None) -> dict:
    """读配置并合并到默认值上，返回完整配置。

    没给 config_file 时读 `<项目根>/tools/doc_kit/config.json`；这个默认路径上
    没有文件就返回默认配置（新项目还没 init-config 是正常状态）。显式给了
    config_file 却读不到，则抛 ConfigError——路径打错不能悄悄按默认值跑。
    相对路径的 config_file 按项目根解释；绝对路径原样使用。

    读取时容忍 UTF-8 BOM。以下情况抛 ConfigError（消息以「配置文件」开头，
    带路径与原因）：文件不存在（仅显式给出的）、不是普通文件、读不出、
    不是 UTF-8、不是 JSON、顶层不是对象、rules 不是对象、某个规则的级别
    不在 error / warning / off 里、limits 不是对象、limits 的已知键不是
    正整数、docs_root 不是非空字符串、exclude 不是字符串列表、
    memory_keywords 不是字符串列表、guard 不是对象。规则号本身认不认识由
    doc_lint 判断，这里只管级别取值。

    参数：project_root —— 项目根目录
    参数：config_file  —— 显式配置文件的路径（相对项目根或绝对路径），None 用默认路径
    返回：dict，合并后的配置
    """
    explicit = config_file is not None
    if explicit:
        path = config_file
        if not os.path.isabs(path):
            path = os.path.join(project_root, path)
    else:
        path = os.path.join(project_root, *CONFIG_FILE.split("/"))
    if not os.path.isfile(path):
        if os.path.exists(path):
            raise ConfigError(t("common.config.not_file", DEFAULT_LANGUAGE, path=path))
        if explicit:
            raise ConfigError(t("common.config.missing", DEFAULT_LANGUAGE, path=path))
        return default_config()
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except OSError as exc:
        raise ConfigError(t("common.config.unreadable", DEFAULT_LANGUAGE,
                            path=path, error=exc))
    if raw.startswith(b"\xef\xbb\xbf"):  # 容忍 UTF-8 BOM
        raw = raw[3:]
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise ConfigError(t("common.config.not_utf8", DEFAULT_LANGUAGE,
                            path=path, error=exc))
    try:
        data = json.loads(text)
    except ValueError as exc:
        raise ConfigError(t("common.config.bad_json", DEFAULT_LANGUAGE,
                            path=path, error=exc))
    if not isinstance(data, dict):
        raise ConfigError(t("common.config.top_level_not_object", DEFAULT_LANGUAGE, path=path))
    # 之后的校验消息按配置文件声明的语言输出；非法语言本身按中文报。
    language = language_of(data)
    # 类型不对的配置会在后续使用处炸成 TypeError，或在排除项里被逐字符拆开
    # 而悄悄失效（例如 exclude 写成字符串），所以在这里统一拦下并抛 ConfigError。
    if "language" in data and data["language"] not in LANGUAGES:
        # 显式写错的语言不能被 language_of 悄悄回落成中文：那会让英文项目
        # 静默使用中文默认值（关键词、路径都不对）。这里必须报配置错误。
        raise ConfigError(t("common.config.bad_language", language,
                            languages=" / ".join(LANGUAGES),
                            value=data["language"], path=path))
    if "docs_root" in data:
        docs_root_value = data["docs_root"]
        if not isinstance(docs_root_value, str) or not docs_root_value:
            raise ConfigError(t("common.config.bad_docs_root", language,
                                value=docs_root_value, path=path))
    if "exclude" in data:
        exclude_value = data["exclude"]
        if not isinstance(exclude_value, list) or not all(
                isinstance(item, str) for item in exclude_value):
            raise ConfigError(t("common.config.bad_exclude", language,
                                value=exclude_value, path=path))
    if "memory_keywords" in data:
        keywords_value = data["memory_keywords"]
        if not isinstance(keywords_value, list) or not all(
                isinstance(item, str) for item in keywords_value):
            raise ConfigError(t("common.config.bad_memory_keywords", language,
                                value=keywords_value, path=path))
    if "guard" in data and not isinstance(data["guard"], dict):
        raise ConfigError(t("common.config.bad_guard", language,
                            value=data["guard"], path=path))
    # flow 段的下游有防御，但类型写错时应当在这里报配置错误，而不是让
    # doc_flow 静默降级（例如 test_paths 写成字符串会被逐字符迭代）。
    flow_value = data.get("flow", {})
    if not isinstance(flow_value, dict):
        raise ConfigError(t("common.config.bad_flow", language,
                            value=flow_value, path=path))
    if "modules" in flow_value:
        modules_value = flow_value["modules"]
        if not isinstance(modules_value, list):
            raise ConfigError(t("common.config.bad_flow_modules", language,
                                value=modules_value, path=path))
        for module in modules_value:
            if not isinstance(module, dict):
                raise ConfigError(t("common.config.bad_flow_module", language,
                                    value=module, path=path))
            paths = module.get("paths", [])
            if (not isinstance(paths, list)
                    or not all(isinstance(item, str) for item in paths)):
                raise ConfigError(t("common.config.bad_flow_module_paths", language,
                                    value=paths, path=path))
    if "test_paths" in flow_value:
        test_paths = flow_value["test_paths"]
        if (not isinstance(test_paths, list)
                or not all(isinstance(item, str) for item in test_paths)):
            raise ConfigError(t("common.config.bad_flow_test_paths", language,
                                value=test_paths, path=path))
    if "trace_level" in flow_value and flow_value["trace_level"] not in ("warning", "error"):
        raise ConfigError(t("common.config.bad_flow_trace_level", language,
                            value=flow_value["trace_level"], path=path))
    for boolean_key in ("require_report", "strict"):
        if boolean_key in flow_value and not isinstance(flow_value[boolean_key], bool):
            raise ConfigError(t("common.config.bad_flow_bool", language,
                                option=boolean_key, value=flow_value[boolean_key], path=path))
    if "escalate_files" in flow_value:
        escalate_value = flow_value["escalate_files"]
        if (not isinstance(escalate_value, int) or isinstance(escalate_value, bool)
                or escalate_value < 1):
            raise ConfigError(t("common.config.bad_flow_escalate_files", language,
                                value=escalate_value, path=path))
    rules = data.get("rules", {})
    if not isinstance(rules, dict):
        raise ConfigError(t("common.config.bad_rules", language, path=path))
    for rule_id, level in rules.items():
        if level not in ALLOWED_RULE_LEVELS:
            raise ConfigError(t("common.config.bad_rule_level", language,
                                rule=rule_id, level=level, path=path))
    limits = data.get("limits", {})
    if not isinstance(limits, dict):
        raise ConfigError(t("common.config.bad_limits", language, path=path))
    for key in _KNOWN_LIMIT_KEYS:
        if key not in limits:
            continue
        value = limits[key]
        # bool 是 int 的子类，True / False 不能当作正整数
        if not isinstance(value, int) or isinstance(value, bool) or value <= 0:
            raise ConfigError(t("common.config.bad_limit_value", language,
                                limit=key, value=value, path=path))
    # 底稿必须按配置文件里的语言选：英文项目要以英文默认值（关键词、路径、
    # 压缩提醒）为底，再叠加项目自己的配置；否则 M02 误报、钩子提醒不触发。
    return deep_merge(default_config(language_of(data)), data)


def to_posix(path: str) -> str:
    """把路径里的反斜杠全部换成正斜杠，供跨平台比较与输出。

    参数：path —— 任意写法的路径
    返回：str，用 / 分隔的路径
    """
    return path.replace("\\", "/")


def rel_posix(path: str, base: str) -> str | None:
    """求 path 相对 base 的 POSIX 路径。

    两边先 normpath + abspath 再比较；path 不在 base 下（含只有公共前缀的
    兄弟目录，如 /a/b 与 /a/bc）返回 None。path 就是 base 本身时返回空串。

    参数：path —— 目标路径
    参数：base —— 基准目录
    返回：str（相对路径、用 / 分隔）或 None（不在 base 下）
    """
    path_abs = os.path.normpath(os.path.abspath(path))
    base_abs = os.path.normpath(os.path.abspath(base))
    try:
        common = os.path.commonpath([path_abs, base_abs])
    except ValueError:  # Windows 上跨盘符时 commonpath 会抛
        return None
    if common != base_abs:
        return None
    rel = os.path.relpath(path_abs, base_abs)
    if rel == os.curdir:
        return ""
    return to_posix(rel)


def docs_root(project_root: str, config: dict) -> str:
    """文档根的绝对路径。

    config 里的 docs_root 为绝对路径时原样使用；否则相对项目根解释。
    缺这个键或值为空时按 `language_of(config)` 的剖面回落到该语言默认文档根
    （中文 `docs/开发文档`，英文 `docs`）。

    参数：project_root —— 项目根目录
    参数：config       —— load_config 返回的配置
    返回：str，文档根的绝对路径
    """
    # 配置里没有 docs_root 时按该语言的剖面回落：中文是 docs/开发文档，
    # 英文是 docs。正常走 load_config 的配置总带 docs_root，这里的回落
    # 服务于最小配置与手工构造的字典。
    configured = config.get("docs_root") or profile(language_of(config))["docs_root"]
    return os.path.abspath(os.path.join(project_root, configured))


@lru_cache(maxsize=None)
def _glob_regex(pattern: str) -> str:
    """把排除项的通配模式翻译成正则源码（供 fnmatch_path 用 fullmatch）。

    翻译规则：`**/` 匹配零或多级目录（`(?:.*/)?`）；其余位置的 `**` 匹配
    任意字符（含 /，`.*`）；`*` 匹配一段非 / 字符（`[^/]*`）；`?` 匹配一个
    非 / 字符（`[^/]`）；其余字符按字面转义。结果按模式缓存，重复调用不重编译。
    """
    parts = []
    i = 0
    size = len(pattern)
    while i < size:
        ch = pattern[i]
        if ch == "*":
            if pattern.startswith("**/", i):
                parts.append("(?:.*/)?")
                i += 3
            elif pattern.startswith("**", i):
                parts.append(".*")
                i += 2
            else:
                parts.append("[^/]*")
                i += 1
        elif ch == "?":
            parts.append("[^/]")
            i += 1
        else:
            parts.append(re.escape(ch))
            i += 1
    return "".join(parts)


def fnmatch_path(path: str, pattern: str) -> bool:
    """用排除项的通配模式匹配一条相对路径（整条匹配，不是子串）。

    参数：path    —— 相对路径（用 / 分隔；反斜杠会先归一化）
    参数：pattern —— 通配模式，语义见 _glob_regex
    返回：bool，整条路径匹配模式时为 True
    """
    return re.fullmatch(_glob_regex(pattern), to_posix(path)) is not None


def is_template(path: str, template_prefix: str = TEMPLATE_PREFIX) -> bool:
    """路径的文件名是否以给定的模板前缀开头（默认中文 `_模板`）。

    只认文件名，不认祖先目录：`详细设计/_模板_x/README.md` 不是模板，
    `详细设计/_模板_x.md` 是。语言剖面里模板前缀不同（英文 `_template`），
    调用方应按配置语言传入 `profile(...)["template_prefix"]`。

    参数：path            —— 文件路径（绝对或相对都可以）
    参数：template_prefix —— 模板文件名前缀；默认 TEMPLATE_PREFIX（中文）
    返回：bool
    """
    name = to_posix(path).rsplit("/", 1)[-1]
    return name.startswith(template_prefix)


def _normalize_rel(rel: str) -> str:
    """把「相对文档根」的路径归一成比较用的形态：/ 分隔、去掉开头的 ./ 与 /。"""
    rel = to_posix(rel)
    while rel.startswith("./"):
        rel = rel[2:]
    return rel.lstrip("/")


def _exclude_patterns(config: dict) -> tuple:
    """全部排除模式：按语言取的内置排除项在前，配置里的 exclude 在后。

    内置排除项随语言变化（中文排除「资料/**」「**/草稿本.md」，英文排除
    「references/**」「**/scratchpad.md」等），不能再用模块级的中文常量。
    """
    prof = profile(language_of(config))
    return tuple(prof["builtin_excludes"]) + tuple(config.get("exclude") or ())


def is_excluded(rel_to_docs: str, config: dict) -> bool:
    """相对文档根的路径是否是「不算文档」的文件：模板、内置排除项、配置追加项。

    模板前缀与内置排除项都按 config 里的 language 取对应剖面；config 里没有
    language（0.4.0 及更早的项目）时按中文处理，行为与迁移前一致。

    参数：rel_to_docs —— 相对文档根的路径（/ 或 \\ 分隔均可）
    参数：config      —— 配置字典（通常来自 load_config）
    返回：bool，命中任一排除条件时为 True
    """
    prof = profile(language_of(config))
    rel = _normalize_rel(rel_to_docs)
    if is_template(rel, prof["template_prefix"]):
        return True
    for pattern in _exclude_patterns(config):
        if fnmatch_path(rel, pattern):
            return True
    return False


def _prunes_subtree(rel_dir: str, config: dict) -> bool:
    """子目录能否整体剪枝（不必再往下走）。

    只对以 `/**` 结尾的模式判定：这类模式匹配到目录本身（相对路径加尾斜杠）
    时，其下任何文件也必然命中同一模式，所以剪枝不改变结果。`**/草稿本.md`
    这类只认文件的模式不参与剪枝。
    """
    probe = rel_dir + "/"
    for pattern in _exclude_patterns(config):
        if pattern.endswith("/**") and fnmatch_path(probe, pattern):
            return True
    return False


def read_text(path: str) -> str | None:
    """容错读文本：去 UTF-8 BOM、按 UTF-8 严格解码、换行统一成 LF。

    读不出（不存在、没权限等）或不是合法 UTF-8 时返回 None，由调用方按
    「无法检查」处理，不抛异常。

    参数：path —— 文件路径
    返回：str（换行已统一为 \\n）或 None（读不出 / 解码失败）
    """
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except OSError:
        return None
    if raw.startswith(b"\xef\xbb\xbf"):
        raw = raw[3:]
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        return None
    return text.replace("\r\n", "\n").replace("\r", "\n")


def iter_md_files(droot: str, config: dict) -> list:
    """列出文档根下所有未被排除的 .md。

    被排除的文件不返回；整体被排除的目录（如 `资料/`）直接剪枝，不再往下走。
    不跟随目录符号链接（避免环）。结果按绝对路径排序，顺序稳定。

    参数：droot  —— 文档根的绝对路径
    参数：config —— load_config 返回的配置
    返回：list[str]，.md 文件的绝对路径，已排序
    """
    found = []
    for dirpath, dirnames, filenames in os.walk(droot):
        rel_dir = to_posix(os.path.relpath(dirpath, droot))
        if rel_dir == ".":
            rel_dir = ""
        dirnames[:] = [
            name for name in dirnames
            if not _prunes_subtree((rel_dir + "/" + name) if rel_dir else name, config)
        ]
        for name in filenames:
            if not name.endswith(".md"):
                continue
            rel = (rel_dir + "/" + name) if rel_dir else name
            if is_excluded(rel, config):
                continue
            found.append(os.path.join(dirpath, name))
    found.sort()
    return found
