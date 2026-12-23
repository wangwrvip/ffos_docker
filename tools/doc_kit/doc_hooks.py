"""doc-kit 钩子入口：Claude Code 五个事件的处理逻辑与几个人工子命令。

职责：
- 读标准输入里的 JSON（Claude Code 传给钩子的事件），按第一个命令行参数分发。
- 维护「轮次状态」：`<系统临时目录>/doc-kit/<session_id>.json`。本脚本只写
  这个状态目录，绝不写项目里的任何文件（计划的全局约束）。
- 任何输入读不到、不是 JSON、内部异常，一律放行（退出码 0）：套件自己的故障
  不能挡住使用者的工作。唯一会返回 2 的情况是子命令拼错，以及 `post-tool`
  发现文档 error（stderr 回给 Claude）。
- `DOC_KIT_HOOKS=off` 或配置里 `hooks.enabled` 为假时整套钩子关闭；
  `DOC_KIT_DEBUG=1` 时把内部异常的 traceback 写到 stderr，便于排查。

项目根解析（不能假定输入里的 `cwd` 就是项目根，Claude 执行过 `cd` 之后它
就不是了）：从起点逐级向上找含 `tools/doc_kit/config.json` 的目录；找不到
再看环境变量 `CLAUDE_PROJECT_DIR`；最后看本脚本所在目录的上两级（套件自己
的根，人工在别处直接运行脚本时用得上）。三步都没有 → None，钩子静默放行。

用法：

    python3 tools/doc_kit/doc_hooks.py <子命令> < 事件.json

子命令见 `SUBCOMMANDS`。`selftest`、`skip-once`、`guard-on` 不读标准输入；
`skip-once` / `guard-on` 把状态目录里的全部开放轮次切到 / 切出临时模式，
是使用者在终端里结束进度守卫的两个出口。
"""
from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import tempfile
import threading
import time
import traceback
from typing import Optional

# 以脚本方式运行时禁止写 .pyc：钩子会被高频调用，安装后不应在目标项目里新增文件。
# 必须在导入同目录的 doc_common / doc_lint 之前设置，否则它们的字节码缓存已经落盘；
# `__main__` 守卫避免影响测试进程导入本模块。
if __name__ == "__main__":
    sys.dont_write_bytecode = True

import doc_common
from doc_common import ConfigError, default_config, docs_root, fnmatch_path, load_config, rel_posix
import doc_lint
import messages

# 全部子命令（顺序即用法提示里的顺序）。前五个对应 Claude Code 的钩子事件，
# 后三个供人工在终端里执行；安装器生成钩子命令时只替换 `<子命令>` 这一个词。
SUBCOMMANDS = ("session-start", "prompt-submit", "post-tool", "pre-compact", "stop",
               "selftest", "skip-once", "guard-on")

# 值为 "off" 时整套钩子关闭（环境变量优先于配置文件里的 hooks.enabled）。
DISABLE_ENV = "DOC_KIT_HOOKS"

# 值为 "1" 时把内部异常的 traceback 写到 stderr。
DEBUG_ENV = "DOC_KIT_DEBUG"

# 状态目录的重定向变量（测试用它把状态文件放进临时目录）。
STATE_DIR_ENV = "DOC_KIT_STATE_DIR"

# 状态文件的格式版本，写进每份状态；将来结构变化时据此迁移或丢弃旧状态。
STATE_VERSION = 1

# 状态文件的存活时间（秒）：超过它的状态文件在每次运行时顺手删除。
STATE_MAX_AGE = 86400

# 修改时间的容差（秒）：文件修改时间比轮次起点晚这么多才算「本轮改的」，
# 避免文件系统时间精度与同一秒内的写入造成误判（stop 的变更集用它做候选判断）。
MTIME_GRACE = 1.0

# 状态文件的固定后缀；清理只认这个后缀，状态目录里的其他文件不动。
_STATE_SUFFIX = ".json"

# 文件名里允许的字符：其余字符（路径分隔符、点、空白、中文等）一律换成下划线，
# 保证 session_id 再怎么写也逃不出状态目录。见 `state_path`。
_SESSION_SAFE_RE = re.compile(r"[^A-Za-z0-9_-]")

# 项目根的标志文件（相对项目根，用 / 分隔）。与 doc_common.CONFIG_FILE 同义，
# 这里按段拼路径，避免再导出一个名字。
_CONFIG_PARTS = ("tools", "doc_kit", "config.json")

# 中文剖面的公开数据只在这里取一次：下面的兼容别名从它派生，避免在源码里
# 再写一遍中文路径与章节名（源码级双语扫描只需放行语言剖面本身）。
_ZH_PROFILE = doc_common.profile("zh")

# 进度记忆里「正在执行」章节的二级标题（中文剖面的兼容别名）。会话启动注入
# 时一律从剖面取 `progress_chapters[0]`，英文项目是 "In progress"。
ACTIVE_TITLE = _ZH_PROFILE["progress_chapters"][0]

# session-start 注入正文的三个上限（设计 5.8）：最多取 SESSION_MAX_LINES 行，
# 每行截到 SESSION_MAX_LINE_CHARS 个字符，正文累计长度（含行间换行）不超过
# SESSION_MAX_TOTAL_CHARS 个字符。
SESSION_MAX_LINES = 20
SESSION_MAX_LINE_CHARS = 200
SESSION_MAX_TOTAL_CHARS = 1200

# 三个记忆文件相对文档根的路径（中文剖面的兼容别名）。函数一律从剖面取实际
# 路径：英文项目是 memory/progress.md、memory/experience.md、memory/scratchpad.md。
_PROGRESS_REL = _ZH_PROFILE["memory_progress"]
_MEMORY_REL = _ZH_PROFILE["memory_experience"]
_DRAFT_REL = _ZH_PROFILE["memory_scratch"]

# 以下中文常量是 0.4.0 的兼容别名：文案仍从 messages.py 的 zh 版本派生，
# 使用处改为按配置语言取词（messages.t(key, language)），常量只为外部引用保留。
TEMP_REMINDER = messages.t("hooks.temp_reminder", "zh")

# 兼容模板：旧用法是 `CONTEXT_REMINDER % 路径`，这里把命名占位换回 %s。
CONTEXT_REMINDER = messages.t("hooks.context_reminder", "zh").replace("%(path)s", "%s")

# `guard.temp_idle_seconds` 缺失或取值非法时使用的空闲间隔（秒）。
DEFAULT_TEMP_IDLE_SECONDS = 900

# 以下同样是 0.4.0 的兼容别名，取值来自消息目录的 zh 版本。
POST_TOOL_PREFIX = messages.t("hooks.post_tool_prefix", "zh")
NEW_DOC_REMINDER = messages.t("hooks.new_doc_reminder", "zh")
NO_OPEN_TURNS = messages.t("hooks.no_open_turns", "zh")
# 旧模板用 %d，命名占位换回后仍可直接 `% count`。
SKIP_ONCE_MESSAGE = messages.t("hooks.skip_once", "zh").replace("%(count)d", "%d")
GUARD_ON_MESSAGE = messages.t("hooks.guard_on", "zh").replace("%(count)d", "%d")

# 写进目标项目 settings.json 的五条钩子事件：(事件名, matcher 或 None,
# 子命令, 超时秒)。matcher 为 None 的事件不带 matcher 键；元组顺序就是
# 设置文件里的排列顺序，测试按这个顺序断言。
HOOK_EVENTS = (
    ("SessionStart", "startup|resume|clear|compact|fork", "session-start", 10),
    ("UserPromptSubmit", None, "prompt-submit", 10),
    ("PostToolUse", "Edit|Write", "post-tool", 20),
    ("PreCompact", None, "pre-compact", 10),
    ("Stop", None, "stop", 15),
)

# 识别「本套件安装的钩子条目」的标记：handler 的 command 或 args 里出现它，
# 就认定这条钩子归本套件管（计划 3 的安装器据此替换旧条目，而不是重复添加）。
KIT_HOOK_MARKER = "doc_kit/doc_hooks.py"

# 脚本相对目标项目根的路径（用 / 分隔）。exec form 的 args 里，它前面会拼上
# `${CLAUDE_PROJECT_DIR}/`，由 Claude Code 在执行时逐参数替换成项目根。
SCRIPT_PATH_IN_TARGET = "tools/doc_kit/doc_hooks.py"

# exec form 里表示「目标项目根」的变量前缀；Claude Code 在 exec form 的每个
# 参数里替换它（shell form 则由 shell 展开同名环境变量）。
_PROJECT_DIR_VAR = "${CLAUDE_PROJECT_DIR}/"

# 跨平台 shell form 的钩子命令模板（设计 5.8 定稿，逐字不能改）：
# 脚本不存在就静默放行；然后依次探测 python3 / python / py -3，只用真正能跑
# Python 3 的解释器（微软商店的占位 python3 会以非 0 退出，因此被跳过）；
# 三个都不可用时同样静默放行。`<子命令>` 是模板里唯一的占位，由
# `shell_command` 替换。整条命令必须保持单行，不能含换行。
HOOK_COMMAND_TEMPLATE = (
    'P="${CLAUDE_PROJECT_DIR}/tools/doc_kit/doc_hooks.py"; [ -f "$P" ] || exit 0; '
    "V='import sys; sys.exit(sys.version_info[0] != 3)'; "
    'if python3 -c "$V" </dev/null >/dev/null 2>&1; then exec python3 "$P" <子命令>; '
    'elif python -c "$V" </dev/null >/dev/null 2>&1; then exec python "$P" <子命令>; '
    'elif py -3 -c "$V" </dev/null >/dev/null 2>&1; then exec py -3 "$P" <子命令>; fi; exit 0'
)


def normalize_path(path: str) -> str:
    """把路径里的反斜杠全部换成正斜杠，供跨平台比较与拼接。

    参数：path —— 任意写法的路径
    返回：str，用 / 分隔的路径
    """
    return path.replace("\\", "/")


def shell_command(subcommand: str) -> str:
    """把钩子命令模板里的 `<子命令>` 换成指定子命令。

    模板本身决定了解释器探测顺序与失败放行行为，这里只做占位替换，保证
    五条钩子命令共用同一份模板、不手抄。

    参数：subcommand —— 子命令名（如 "post-tool"，须在 `SUBCOMMANDS` 里）
    返回：str，单行的 shell 命令（不含换行）
    """
    return HOOK_COMMAND_TEMPLATE.replace("<子命令>", subcommand)


def split_python_cmd(cmd: str) -> list:
    """把一条解释器命令拆成参数列表，供 exec form 使用。

    按空白拆分，双引号里的空白不算分隔（在成对的 `"` 处进入 / 退出引用
    状态），拆完后所有双引号都去掉。拆出的第一段是解释器路径：当它既不是
    绝对路径、又含路径分隔符（`/` 或当前平台的 `os.sep`）时，用
    `os.path.abspath` 转成绝对路径（测试指定在套件根下运行时，相对路径的
    解释器不会因为钩子的工作目录不同而找不到）。判据同时认 `/` 与 `os.sep`：
    Windows 上 `venv/bin/python` 与 `venv\\python` 两种相对写法都要转，POSIX
    上 `venv/python` 同理。光名字（如 `py`）与别的平台的盘符路径（如 Linux 上
    的 `C:\\Program Files\\…`，只含 `\\` 不含 `/`）原样保留。

    参数：cmd —— 解释器命令，如 `"py -3"`、`"/venv/bin/python"`、
                `'"C:\\Program Files\\Python\\python.exe" -u'`
    返回：list[str]，拆开后的各段；`cmd` 为空时返回空列表
    """
    parts = []
    current = []        # 当前正在拼的那一段
    quoted = False      # 是否处在双引号内
    for char in cmd:
        if char == '"':
            quoted = not quoted
            continue
        if char.isspace() and not quoted:
            if current:
                parts.append("".join(current))
                current = []
            continue
        current.append(char)
    if current:
        parts.append("".join(current))
    if parts and not os.path.isabs(parts[0]) and ("/" in parts[0] or os.sep in parts[0]):
        parts[0] = os.path.abspath(parts[0])
    return parts


def _hook_entry(matcher: Optional[str], handler: dict) -> dict:
    """组装设置文件里一条事件的一个 matcher 分组。

    `matcher` 为空（None）的事件不带这个键：Claude Code 把没有 matcher 的
    分组视为匹配全部。

    参数：matcher —— 事件匹配模式；None 表示不限制
    参数：handler —— 该事件要执行的钩子处理器（`{"type": "command", …}`）
    返回：dict，`{"matcher": …, "hooks": [handler]}`；无 matcher 时不含该键
    """
    entry = {"hooks": [handler]}
    if matcher is not None:
        entry["matcher"] = matcher
    return entry


def hook_settings(python_cmd: Optional[str] = None) -> dict:
    """生成要合并进目标项目 `settings.json` 的钩子片段（设计 5.8）。

    两种形态：
    - `python_cmd` 为 None（默认）→ **shell form**：每个事件的处理器是
      `{"type": "command", "timeout": 超时, "command": shell_command(子命令)}`，
      即上面那条跨平台命令模板。
    - `python_cmd` 给出（如 `"py -3"`、`"/venv/bin/python"`）→ **exec form**：
      `split_python_cmd` 拆出的第一段作为 `command`，其余各段排在
      `[脚本路径, 子命令]` 前面作为 `args`。脚本路径写成
      `${CLAUDE_PROJECT_DIR}/tools/doc_kit/doc_hooks.py`，由 Claude Code 在执行
      时逐参数替换成项目根（与 shell form 里的 `$P` 等价）。

    `python_cmd` 为空串或纯空白时没有可执行内容，生成的 `"command": ""`
    会让 Claude Code 每次事件都执行失败；这种调用是使用者的输入错误，直接
    抛 `ValueError`，而不是悄悄生成一份坏配置。

    返回值的形状与设计 5.8 的片段一致：

        {"hooks": {事件名: [{"matcher": …（没有 matcher 的事件不带）, "hooks": [handler]}]}}

    参数：python_cmd —— 解释器命令；None 表示用 shell form
    返回：dict，可直接 `json.dump` 的钩子配置片段
    异常：`ValueError` —— `python_cmd` 为空串或纯空白
    """
    if python_cmd is not None and not python_cmd.strip():
        raise ValueError(messages.t("hooks.python_cmd_required", doc_common.DEFAULT_LANGUAGE))
    hooks = {}
    parts = split_python_cmd(python_cmd) if python_cmd is not None else []
    for event, matcher, subcommand, timeout in HOOK_EVENTS:
        if python_cmd is None:
            handler = {"type": "command", "timeout": timeout,
                       "command": shell_command(subcommand)}
        else:
            handler = {"type": "command", "timeout": timeout,
                       "command": parts[0] if parts else "",
                       "args": parts[1:] + [_PROJECT_DIR_VAR + SCRIPT_PATH_IN_TARGET, subcommand]}
        hooks[event] = [_hook_entry(matcher, handler)]
    return {"hooks": hooks}


def is_kit_handler(handler: dict) -> bool:
    """判断一条钩子处理器是不是本套件安装的。

    把 handler 的 `command` 与 `args` 列表里的每个字符串都把反斜杠归一成
    `/` 后查找 `KIT_HOOK_MARKER`，任意命中即返回 True（`type` 不参与判断，
    只看实际要执行的命令文本）；两者都没有时不命中——例如 `prompt` 类型
    的处理器即使提示文字里出现标记也不认。标记是文件路径，归一化让
    Windows 写法（`doc_kit\\doc_hooks.py`）也能被识别出来。

    参数：handler —— 设置文件里的一条钩子处理器（可能是任意 JSON 值）
    返回：bool，属于本套件时为 True
    """
    if not isinstance(handler, dict):
        return False
    command = handler.get("command")
    if isinstance(command, str) and KIT_HOOK_MARKER in normalize_path(command):
        return True
    args = handler.get("args")
    if isinstance(args, (list, tuple)):
        for arg in args:
            if isinstance(arg, str) and KIT_HOOK_MARKER in normalize_path(arg):
                return True
    return False


def _has_config(directory: str) -> bool:
    """判断一个目录是不是「装了套件的项目根」。

    只认这个目录本身，不向上找：判定标准是目录下存在
    `tools/doc_kit/config.json`。

    参数：directory —— 待判断的目录
    返回：bool，该目录含配置文件时为 True
    """
    if not directory:
        return False
    return os.path.isfile(os.path.join(directory, *_CONFIG_PARTS))


def find_project_root(start: str, env: dict = None) -> str | None:
    """解析项目根：离起点最近的、含 `tools/doc_kit/config.json` 的目录。

    依次尝试三步，任何一步命中就返回：
    1) 从 `start` 逐级向上找。`start` 指向已不存在的目录时同样从该位置向上，
       所以 Claude 进过的目录被删掉之后仍能靠父目录里的套件找到项目根。
    2) `env`（默认 `os.environ`）里的 `CLAUDE_PROJECT_DIR`。只认它本身，
       不向上找——它是会话启动时的项目根，写错了不该被祖先目录掩盖。
    3) 本脚本所在目录的上两级（即套件自己的根）。每次调用按当时的 `__file__`
       计算，不缓存成模块常量，测试据此模拟「哪里都没装」。

    比较前先把 `start` 里的反斜杠归一成 `/`，并转成绝对路径。

    参数：start —— 起点（通常是事件的 cwd 或当前目录）
    参数：env   —— 环境变量字典；None 时用 `os.environ`
    返回：str | None，项目根的绝对路径；三步都没找到时为 None
    """
    environ = os.environ if env is None else env
    if start:
        current = os.path.abspath(normalize_path(start))
        while True:
            if _has_config(current):
                return current
            parent = os.path.dirname(current)
            if parent == current:   # 已到文件系统根（如 "/"），不再向上
                break
            current = parent
    project_dir = (environ.get("CLAUDE_PROJECT_DIR") or "").strip()
    if project_dir:
        project_dir = os.path.abspath(normalize_path(project_dir))
        if _has_config(project_dir):
            return project_dir
    script_dir = os.path.dirname(os.path.abspath(__file__))
    kit_root = os.path.dirname(os.path.dirname(script_dir))
    if _has_config(kit_root):
        return kit_root
    return None


def hooks_enabled(config: dict, environ: dict = None) -> bool:
    """判断钩子是否启用：环境变量 `DOC_KIT_HOOKS=off` 或配置关闭时返回 False。

    环境变量优先于配置：`DOC_KIT_HOOKS` 的值去掉首尾空白、忽略大小写后是
    `off` 就关闭。配置侧看 `config["hooks"]["enabled"]`，缺这个键时按启用
    处理（与默认配置一致）。

    参数：config  —— `doc_common.load_config` 返回的完整配置
    参数：environ —— 环境变量字典；None 时用 `os.environ`
    返回：bool，钩子启用时为 True
    """
    environ = os.environ if environ is None else environ
    if (environ.get(DISABLE_ENV) or "").strip().lower() == "off":
        return False
    hooks = config.get("hooks") if isinstance(config, dict) else None
    enabled = hooks.get("enabled", True) if isinstance(hooks, dict) else True
    return bool(enabled)


def resolve_project(start: str, environ: dict = None) -> tuple | None:
    """解析项目根并读出配置：每个事件子命令的公共起点。

    依次做三件事，任何一步不成立都返回 None（调用方据此放行，什么都不输出）：
    1) `find_project_root(start, environ)` 找到项目根；
    2) `load_config` 读出并合并配置；配置文件损坏（ConfigError）时返回 None；
    3) `hooks_enabled(config, environ)` 确认钩子没被环境变量或配置关掉。

    参数：start   —— 起点（通常是事件 JSON 里的 `cwd`）
    参数：environ —— 环境变量字典；None 时用 `os.environ`
    返回：tuple | None，`(项目根绝对路径, 完整配置)`；任何一步失败时为 None
    """
    environ = os.environ if environ is None else environ
    project_root = find_project_root(start, environ)
    if project_root is None:
        return None
    try:
        config = load_config(project_root)
    except ConfigError:
        return None
    if not hooks_enabled(config, environ):
        return None
    return (project_root, config)


def _profile(config: dict) -> dict:
    """配置对应的语言剖面。

    语言取配置里的 `language`；缺失或非法时按中文处理（0.4.0 及更早的项目
    没有这个键）。钩子读取记忆路径与进度章节名都从这里取，英文项目才能定位
    `docs/memory/progress.md` 与 "In progress"。

    参数：config —— 完整配置（可能是任意对象，language_of 会兜底）
    返回：dict，该语言的剖面
    """
    return doc_common.profile(doc_common.language_of(config))


def _memory_doc_path(project_root: str, config: dict, rel: str) -> str:
    """求文档根下某个记忆文件的绝对路径。

    文档根由 `doc_common.docs_root` 按配置定位（可能是绝对路径或相对项目根），
    `rel` 是相对文档根、用 / 分隔的路径。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    参数：rel          —— 相对文档根的路径（用 / 分隔）
    返回：str，记忆文件的绝对路径
    """
    return os.path.join(docs_root(project_root, config), *rel.split("/"))


def progress_path(project_root: str, config: dict) -> str:
    """进度记忆的绝对路径（按配置语言取剖面）。

    中文是 `<文档根>/记忆/进度记忆.md`，英文是 `<文档根>/memory/progress.md`。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    返回：str，进度记忆的绝对路径
    """
    return _memory_doc_path(project_root, config, _profile(config)["memory_progress"])


def memory_path(project_root: str, config: dict) -> str:
    """经验记忆的绝对路径（按配置语言取剖面）。

    中文是 `<文档根>/记忆/经验记忆.md`，英文是 `<文档根>/memory/experience.md`。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    返回：str，经验记忆的绝对路径
    """
    return _memory_doc_path(project_root, config, _profile(config)["memory_experience"])


def draft_path(project_root: str, config: dict) -> str:
    """草稿本的绝对路径（按配置语言取剖面）。

    中文是 `<文档根>/记忆/草稿本.md`，英文是 `<文档根>/memory/scratchpad.md`。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    返回：str，草稿本的绝对路径
    """
    return _memory_doc_path(project_root, config, _profile(config)["memory_scratch"])


def relative(project_root: str, path: str) -> str:
    """求注入文字里展示的路径：相对项目根、用 / 分隔。

    路径不在项目根下时（例如配置把 docs_root 指到了项目根之外）无法求相对
    路径，回落到绝对路径（同样把反斜杠换成 /），保证结果始终可展示。

    参数：project_root —— 项目根目录
    参数：path         —— 目标路径
    返回：str，相对项目根的 POSIX 路径，或回落到绝对 POSIX 路径
    """
    # macOS 的 /var 与 /private/var、Windows 的短路径与长路径会让同一个
    # 文件出现两种写法；比较前先统一成真实路径，否则「文档根下」判定会失效。
    project_root = os.path.realpath(project_root)
    path = os.path.realpath(path)
    rel = rel_posix(path, project_root)
    if rel is not None:
        return rel
    return normalize_path(os.path.abspath(path))


def state_dir(environ: dict = None) -> str:
    """求状态目录：`DOC_KIT_STATE_DIR` 指定的目录，或系统临时目录下的 `doc-kit`。

    参数：environ —— 环境变量字典；None 时用 `os.environ`
    返回：str，状态目录的路径（不保证已经存在，`save_state` 会建）
    """
    environ = os.environ if environ is None else environ
    override = environ.get(STATE_DIR_ENV)
    if override:
        return override
    return os.path.join(tempfile.gettempdir(), "doc-kit")


def state_path(session_id: str) -> str | None:
    """求某个会话的状态文件路径。

    文件名里只保留字母、数字、下划线与连字符，其余字符（含 `.`、`/`、`\\`、
    空白、中文）一律换成下划线，并截到 100 个字符；因此 `../x` 之类的
    session_id 也只会落在状态目录里。session_id 为空（或不是字符串）时
    不记状态，返回 None。

    参数：session_id —— Claude Code 事件里的会话号
    返回：str | None，状态文件的绝对路径；没有合法会话号时为 None
    """
    if not isinstance(session_id, str) or not session_id:
        return None
    safe = _SESSION_SAFE_RE.sub("_", session_id)[:100]
    return os.path.join(state_dir(), safe + _STATE_SUFFIX)


def load_state(session_id: str) -> dict | None:
    """读取某个会话的轮次状态。

    状态文件不存在、读不出、不是 UTF-8、不是 JSON、或顶层不是对象时返回
    None——调用方据此按「没有开放的轮次」放行，而不是抛异常。

    参数：session_id —— 会话号
    返回：dict | None，状态字典；不可用时为 None
    """
    path = state_path(session_id)
    if path is None:
        return None
    try:
        with open(path, "r", encoding="utf-8") as fh:
            data = json.load(fh)
    except (OSError, ValueError):
        return None
    return data if isinstance(data, dict) else None


def save_state(state: dict) -> None:
    """把一份轮次状态写到它的状态文件。

    `state["session_id"]` 为空时什么都不写。状态目录不存在时先建出来（含
    多级父目录）。内容按 UTF-8、不转义中文写出。

    参数：state —— 状态字典，至少要有 `session_id`
    """
    path = state_path(state.get("session_id"))
    if path is None:
        return
    directory = os.path.dirname(path)
    if directory:
        # 用 exist_ok 而不是「先 isdir 再建」：多个钩子进程首次并发创建状态目录时，
        # 输家不该因为 FileExistsError 丢掉自己那份状态（异常会被 main 静默吞掉）。
        os.makedirs(directory, exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="\n") as fh:
        json.dump(state, fh, ensure_ascii=False)


def close_turn(session_id: str) -> None:
    """删除某个会话的状态文件，表示本轮结束。

    文件本来就不存在（或会话号为空）时什么都不做，不抛异常。

    参数：session_id —— 会话号
    """
    path = state_path(session_id)
    if path is None:
        return
    try:
        os.remove(path)
    except OSError:
        pass


def cleanup_old_states(now: float) -> int:
    """删除状态目录里超过 `STATE_MAX_AGE` 秒没有改动的状态文件。

    只处理 `.json` 结尾的普通文件；目录不存在、单个文件删不掉（权限等）
    都跳过，不抛异常——清理失败不能挡住钩子。

    参数：now —— 当前时间（epoch 秒），由调用方传入便于测试拨时钟
    返回：int，实际删除的文件个数
    """
    directory = state_dir()
    try:
        names = os.listdir(directory)
    except OSError:
        return 0
    cutoff = now - STATE_MAX_AGE
    removed = 0
    for name in names:
        if not name.endswith(_STATE_SUFFIX):
            continue
        path = os.path.join(directory, name)
        try:
            if os.path.getmtime(path) < cutoff:
                os.remove(path)
                removed += 1
        except OSError:
            continue
    return removed


def _now() -> float:
    """当前时间（epoch 秒）；测试替换它来拨动时钟。

    返回：float，当前时间戳
    """
    return time.time()


def parse_porcelain_z(text: str) -> list:
    """解析 `git status --porcelain -z` 的输出，返回其中的路径列表。

    记录之间、以及重命名 / 复制记录的两个路径之间都用 NUL 分隔；每条记录的
    格式是「两个状态字符、一个空格、路径」（如 `?? app.cpp`）。重命名 / 复制
    的记录（状态字符里含 `R` 或 `C`）在 NUL 分隔下是「新路径、旧路径」两条，
    只保留前面的新路径，并跳过后面那条旧路径。以 `/` 结尾的项是 git 折叠的
    未跟踪目录（如 `?? docs/`），不是文件，丢弃。

    参数：text —— `git status --porcelain -z` 的标准输出
    返回：list[str]，路径列表（相对仓库根、用 / 分隔；保持 git 给出的顺序）
    """
    records = text.split("\0")
    paths = []
    index = 0
    while index < len(records):
        record = records[index]
        index += 1
        if not record:
            continue
        status = record[:2]
        path = record[3:]
        if "R" in status or "C" in status:
            # 下一条记录是重命名 / 复制前的旧路径，不属于本轮检查对象，跳过。
            if index < len(records):
                index += 1
        if not path or path.endswith("/"):
            continue
        paths.append(path)
    return paths


def git_snapshot(project_root: str) -> list | None:
    """取轮次开始时的 git 工作区快照：`git status --porcelain -z` 里的文件路径。

    先跑 `git status --porcelain -z -uall`，退出码非 0（不是 git 仓库、git
    缺失等）时返回 None，调用方据此把「没有快照」当成「非 git 项目」。
    `-uall` 让 git 逐个列出未跟踪文件，而不是把整个未跟踪目录折叠成一条
    `?? dir/`——快照与 stop 的变更集必须用同一口径，否则轮次开始前就存在的
    未跟踪文件（尤其在新建目录里）会被当成「本轮改的」。成功后再用
    `git rev-parse --show-toplevel` 取仓库根——`--porcelain` 的路径相对仓库
    根，而不是相对项目根（项目根可能是仓库里的一个子目录）——把解析出的
    相对路径拼成绝对路径，排序后返回。

    参数：project_root —— 项目根目录
    返回：list[str] | None，有改动的文件绝对路径（已排序）；非 git 仓库为 None
    """
    code, out, _err = doc_lint.git_output(project_root, "status", "--porcelain", "-z", "-uall")
    if code != 0:
        return None
    root_code, root_out, _err = doc_lint.git_output(project_root, "rev-parse", "--show-toplevel")
    if root_code != 0:
        return None
    toplevel = root_out.strip()
    if not toplevel:
        return None
    snapshot = [os.path.join(toplevel, *rel.split("/")) for rel in parse_porcelain_z(out)]
    snapshot.sort()
    return snapshot


def _path_key(path: str) -> str:
    """路径的比较键：归一化大小写与分隔符，用来判断两份清单里是不是同一个文件。

    Windows 上同一个路径可能写成 `C:\\a\\b`，也可能是 `/c/a/b` 的不同大小写；
    直接比字符串会漏判。`normcase` 在 Windows 上转小写并把 `/` 换成 `\\`，
    在 POSIX 上原样返回。

    参数：path —— 任意写法的路径
    返回：str，用于比较的键
    """
    return os.path.normcase(os.path.normpath(path))


def _guard_dict(config: dict) -> dict:
    """取配置里的 `guard` 段；缺失或不是对象时返回空字典。

    `load_config` 只保证 `guard` 是对象，各字段的类型由使用处自己兜底，
    所以这里统一取一次，调用方不必反复判断类型。

    参数：config —— `load_config` 返回的完整配置（可能是任意对象）
    返回：dict，`guard` 段；不可用时为 `{}`
    """
    guard = config.get("guard") if isinstance(config, dict) else None
    return guard if isinstance(guard, dict) else {}


def _guard_scope(guard: dict) -> str:
    """取 `guard.scope`（守卫范围）：不是字符串时按默认的 `code` 处理。

    合法取值是 `code`（只盯文档目录之外的改动）、`all`（文档改动也要同步
    进度）、`off`（不守卫）；未知取值按 `code` 处理，避免配置写错就把守卫关掉。

    参数：guard —— `_guard_dict` 返回的字典
    返回：str，`code` / `all` / `off` 之一
    """
    scope = guard.get("scope")
    return scope if isinstance(scope, str) else "code"


def _guard_ignore(project_root: str, config: dict) -> list:
    """取 `guard.ignore` 的通配模式（相对项目根），并按 `scope` 调整。

    非字符串或空串的条目丢弃。`scope == "all"` 时，等于「文档根相对路径 +
    `/**`」的那一条不生效——`all` 的语义正是「文档改动也要同步进度记忆」，
    而默认忽略列表里恰好有这一条用来实现 `code` 的语义。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    返回：list[str]，实际生效的忽略模式（用 / 分隔、相对项目根）
    """
    guard = _guard_dict(config)
    patterns = guard.get("ignore")
    if not isinstance(patterns, (list, tuple)):
        return []
    scope = _guard_scope(guard)
    docs_rel = rel_posix(docs_root(project_root, config), project_root)
    docs_pattern = (docs_rel + "/**") if docs_rel else None
    result = []
    for pattern in patterns:
        if not isinstance(pattern, str) or not pattern:
            continue
        if scope == "all" and docs_pattern is not None and pattern == docs_pattern:
            continue
        result.append(pattern)
    return result


def _drop_git_ignored(toplevel: str, paths: list) -> list:
    """去掉已被 git 忽略的路径。用一次 `git check-ignore -z --stdin` 批量筛。

    `git status --porcelain` 默认不列被忽略的**未跟踪**文件，但**被跟踪**且
    匹配忽略规则的文件仍会列出来；后一种要靠 `check-ignore` 筛掉。这里加
    `--no-index`：不加时 `check-ignore` 会把索引里已跟踪的文件当成「没被
    忽略」而不报告（实测如此），筛不掉目标文件。`--no-index` 的残余风险是：
    用户刻意 force-add 的「已跟踪但匹配忽略规则」文件，其改动也会被当成
    「已忽略」而不进变更集；这是任务说明要求的口径。

    参数 `paths` 是绝对路径；内部先转成相对仓库根的路径再喂给
    `check-ignore`（输出会原样回显输入）。git 缺失、命令故障（退出码既不是
    0 也不是 1）时返回**空列表**：这是 fail-open——本轮没有可确认的改动，
    stop 放行，不能因为 git 的一次抖动把用户拦住。

    参数：toplevel —— 仓库根目录
    参数：paths    —— 待筛的绝对路径列表
    返回：list[str]，去掉被忽略项之后的绝对路径列表（保持原顺序）；git 故障
          时为 `[]`
    """
    rels = []
    for path in paths:
        rel = rel_posix(path, toplevel)
        if rel:
            rels.append(rel)
    if not rels:
        return list(paths)
    try:
        proc = subprocess.run(
            ["git", "-C", toplevel, "--no-optional-locks",
             "check-ignore", "-z", "--no-index", "--stdin"],
            input="\0".join(rels) + "\0",
            stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True, encoding="utf-8", errors="replace")
    except OSError:
        return []
    if proc.returncode not in (0, 1):   # 0 有命中、1 无命中、其余是故障
        return []
    ignored = set(item for item in proc.stdout.split("\0") if item)
    result = []
    for path in paths:
        rel = rel_posix(path, toplevel)
        if rel is not None and rel in ignored:
            continue
        result.append(path)
    return result


def changed_set(project_root: str, state: dict, config: dict) -> list:
    """算出本轮改动里需要同步进进度记忆的文件（stop 的变更集）。

    算法（设计 5.8）：
    1) `git status --porcelain -z -uall` 退出码非 0（不是仓库、git 缺失等）
       → 返回空列表，守卫放行；再用 `git rev-parse --show-toplevel` 取仓库
       根，把 `parse_porcelain_z` 的结果拼成绝对路径。`-uall` 让 git 逐个
       列出未跟踪文件，而不是把新建的整个目录折叠成 `?? dir/`——「新建一个
       模块目录并放入代码」是最常见的改动形态，折叠项会被 `parse_porcelain_z`
       丢弃，守卫会因此完全失效。
    2) 候选条件：文件不在轮次开始的快照里，**或**文件存在且修改时间晚于
       `turn_start + MTIME_GRACE`（容差避免同一秒内的写入被误判）。快照由
       `git_snapshot` 用同样的 `-uall` 口径拍摄。
    3) 去掉命中 `guard.ignore` 的路径；`guard.scope == "all"` 时文档根那一条
       忽略规则不生效（见 `_guard_ignore`）。
    4) 去掉已被 git 忽略的路径（见 `_drop_git_ignored`）。

    结果按相对项目根的路径排序，保证提示文字的顺序稳定。

    参数：project_root —— 项目根目录
    参数：state        —— 本轮的轮次状态（用到 `turn_start`、`snapshot`）
    参数：config       —— 完整配置
    返回：list[str]，需要同步进度的文件绝对路径；非 git 仓库为 `[]`
    """
    code, out, _err = doc_lint.git_output(project_root, "status", "--porcelain", "-z", "-uall")
    if code != 0:
        return []
    root_code, root_out, _err = doc_lint.git_output(project_root, "rev-parse", "--show-toplevel")
    if root_code != 0:
        return []
    toplevel = root_out.strip()
    if not toplevel:
        return []

    turn_start = state.get("turn_start")
    if not isinstance(turn_start, (int, float)) or isinstance(turn_start, bool):
        turn_start = 0.0
    snapshot = state.get("snapshot")
    known = set()                       # 轮次开始时就已经有改动的文件（比较键）
    if isinstance(snapshot, list):
        for path in snapshot:
            if isinstance(path, str) and path:
                known.add(_path_key(path))

    candidates = []
    for rel in parse_porcelain_z(out):
        path = os.path.join(toplevel, *rel.split("/"))
        if _path_key(path) not in known:
            candidates.append(path)     # 轮次开始时还没有改动：一定是本轮改的
            continue
        try:
            mtime = os.path.getmtime(path)
        except OSError:
            continue                    # 快照里就有、文件又不存在（已删除）→ 不算本轮
        if mtime > turn_start + MTIME_GRACE:
            candidates.append(path)     # 快照里就有，但本轮又改过

    patterns = _guard_ignore(project_root, config)
    kept = []
    for path in candidates:
        # 忽略模式相对项目根写；项目外的文件求不出相对路径，回落到绝对路径，
        # 这样不会误命中任何相对模式。
        shown = relative(project_root, path)
        if any(fnmatch_path(shown, pattern) for pattern in patterns):
            continue
        kept.append(path)

    kept = _drop_git_ignored(toplevel, kept)
    kept.sort(key=lambda item: relative(project_root, item))
    return kept


def _block_reason(project_root: str, changed: list, language=doc_common.DEFAULT_LANGUAGE,
                  flow_gaps=None) -> str:
    """构造 stop 拦截时回给 Claude 的 `reason` 文字。

    第一行报变更集大小；其下列出最多 10 个相对路径，超过 10 个时追加一行
    「…（等 N 个）」；然后是收尾动作（重写「正在执行」、在「已执行」顶部
    新增一条）；最后给出临时任务的出口，使用实际运行本脚本的 `sys.executable`
    与本脚本绝对路径，避免提示一个机器上不存在的解释器名字。

    参数：project_root —— 项目根目录
    参数：changed      —— `changed_set` 的结果（非空）
    参数：language     —— 提示文字的语言
    返回：str，多行提示文本（不含结尾换行）
    """
    lines = [messages.t("hooks.stop.header", language, count=len(changed))]
    lines.extend("  " + relative(project_root, path) for path in changed[:10])
    if len(changed) > 10:
        lines.append(messages.t("hooks.stop.more", language, count=len(changed)))
    lines.append(messages.t("hooks.stop.instructions", language))
    lines.append(messages.t("hooks.stop.temp_hint", language,
                            python=sys.executable, script=os.path.abspath(__file__)))
    if flow_gaps:
        lines.append("")
        lines.append(messages.t("hooks.stop.flow_gaps", language,
                                count=len(flow_gaps),
                                items="\n".join("  - %s：%s %s" % (
                                    item["id"], item["hint"], item.get("path") or "")
                                    for item in flow_gaps)))
    return "\n".join(lines)


def new_state(now: float, project_root: str) -> dict:
    """开一份新的轮次状态（尚未保存，`session_id` 由调用方填）。

    字段与测试里的完整状态一致：格式版本 `STATE_VERSION`、`session_id` 为空串、
    项目根、`turn_start` 为 `now`、快照为 `git_snapshot(project_root)`（非 git
    项目为 None）、拦截计数 `blocks` 为 0、`temp_mode` 为 False、
    `temp_released_at` 为 None。

    参数：now          —— 本轮起点时间（epoch 秒）
    参数：project_root —— 项目根目录
    返回：dict，一份新的轮次状态
    """
    return {
        "version": STATE_VERSION,
        "session_id": "",
        "project_root": project_root,
        "turn_start": now,
        "snapshot": git_snapshot(project_root),
        "blocks": 0,
        "temp_mode": False,
        "temp_released_at": None,
    }


def _hits_any(prompt: str, keywords) -> bool:
    """判断提示词里是否出现关键词列表中的任意一个词。

    关键词来自配置的 `guard.temp_keywords` / `guard.context_keywords`：不是
    列表（或元素不是非空字符串）时一律跳过，不抛异常。

    参数：prompt   —— 用户提示词
    参数：keywords —— 关键词列表（可能不是列表）
    返回：bool，命中任意一个关键词时为 True
    """
    if not isinstance(keywords, (list, tuple)):
        return False
    return any(isinstance(word, str) and word and word in prompt for word in keywords)


def _prompt_submit(project_root: str, config: dict, payload: dict) -> tuple:
    """prompt-submit：登记轮次起点、按关键词提醒、维护临时模式。

    八步逻辑（设计 5.8）：
    1) 提示词分别与 `guard.temp_keywords` / `guard.context_keywords` 匹配，
       得到临时命中和上下文命中。
    2) 读本会话现有状态；处于临时模式且 `temp_released_at` 存在、距现在不到
       `guard.temp_idle_seconds` 秒，算临时模式延续。
    3) 有状态、处于临时模式、但本轮既没命中临时关键词也不在延续期内 → 旧轮次
       作废（临时模式结束），随后按「没有状态」开新轮次。
    4) 没有状态 → `new_state(now, project_root)`；已有开放轮次则保留起点与
       快照，不重置。
    5) 临时命中或临时延续 → 把状态标成临时模式。
    6) 有会话号才保存状态；没有会话号就只输出提醒、什么都不记。
    7) 输出提醒（临时在前、上下文在后），命中几条输出几行；都没有时输出空。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    参数：payload      —— 事件字典（用到 `prompt`、`session_id`）
    返回：tuple，`(0, 提醒文本, "")`
    """
    now = _now()
    guard = config.get("guard")
    if not isinstance(guard, dict):
        guard = {}
    prompt = payload.get("prompt")
    if not isinstance(prompt, str):
        prompt = ""

    hit_temp = _hits_any(prompt, guard.get("temp_keywords"))
    hit_ctx = _hits_any(prompt, guard.get("context_keywords"))

    idle = guard.get("temp_idle_seconds", DEFAULT_TEMP_IDLE_SECONDS)
    if not isinstance(idle, (int, float)) or isinstance(idle, bool):
        idle = DEFAULT_TEMP_IDLE_SECONDS

    session_id = payload.get("session_id")
    current = load_state(session_id)

    temp_continuing = False
    if current is not None and current.get("temp_mode"):
        released = current.get("temp_released_at")
        if isinstance(released, (int, float)) and not isinstance(released, bool):
            temp_continuing = now - released < idle

    state = current
    if (state is not None and state.get("temp_mode")
            and not hit_temp and not temp_continuing):
        # 临时模式已结束：旧轮次作废，下面的 new_state 会以本轮为新的起点。
        state = None
    if state is None:
        state = new_state(now, project_root)
    if hit_temp or temp_continuing:
        state["temp_mode"] = True

    if isinstance(session_id, str) and session_id:
        state["session_id"] = session_id
        save_state(state)

    language = doc_common.language_of(config)
    reminders = []
    if hit_temp:
        reminders.append(messages.t("hooks.temp_reminder", language))
    if hit_ctx:
        progress = relative(project_root, progress_path(project_root, config))
        reminders.append(messages.t("hooks.context_reminder", language, path=progress))
    return (0, "\n".join(reminders), "")


def _cwd() -> str:
    """当前工作目录；取不到（目录已被删除等）时返回空串。

    返回：str，当前目录的绝对路径；失败时为空串
    """
    try:
        return os.getcwd()
    except OSError:
        return ""


def _selftest() -> tuple:
    """自检：一行说明本机钩子的运行条件，供安装器确认「钩子真的能跑」。

    项目根按 `find_project_root(_cwd(), os.environ)` 解析；找不到就用默认
    配置。配置文件损坏时同样回落到默认配置，保证自检始终能给出那一行
    （自检本身也不该挡住工作）。

    输出格式：
        doc-kit selftest: python=<版本> exe=<解释器> root=<项目根或 none> hooks=<on 或 off>

    返回：tuple，恒为 `(0, 那一行, "")`
    """
    root = find_project_root(_cwd(), os.environ)
    if root:
        try:
            config = load_config(root)
        except ConfigError:
            config = default_config()
    else:
        config = default_config()
    enabled = hooks_enabled(config, os.environ)
    line = ("doc-kit selftest: python=%d.%d.%d exe=%s root=%s hooks=%s"
            % (sys.version_info[0], sys.version_info[1], sys.version_info[2],
               sys.executable, root or "none", "on" if enabled else "off"))
    return (0, line, "")


# 「正在执行」正文里任务文档路径的形态：任意一串非空白/标点字符后接 `tasks/`，
# 以 `.md` 结尾。中英文项目共用；`任务列表/` 只是中文项目路径的一段。
_TASK_DOC_RE = re.compile(
    r"[^\s`'\"()（）<>，,；;：:]+/tasks/[^\s`'\"()（）<>，,；;：:]+?\.md")
# 登记表任务的指针只带编号；`TASK-001` 这类写法在「正在执行」里直接可见。
# 用前后 lookaround 而不是 `\b`：CJK 也是 \w，`TASK-001登录` 里没有 ASCII 边界。
_TASK_ID_RE = re.compile(r"(?<![A-Za-z0-9])TASK-\d{3,}(?![A-Za-z0-9])")


def _task_doc_from_text(text: str) -> Optional[str]:
    """从「正在执行」正文里找出任务文档的相对路径。

    只认包含 `tasks/` 一段、以 `.md` 结尾的路径；取第一个匹配。路径外面
    常用的反引号与括号不在匹配范围内，因此返回值可以直接展示。

    参数：text —— 进度记忆正文（可以是 None/空串）
    返回：str | None，任务文档路径；找不到时为 None
    """
    if not text:
        return None
    match = _TASK_DOC_RE.search(text)
    return match.group(0) if match else None


def _task_pointer_from_text(text: str) -> Optional[str]:
    """从「正在执行」正文里找任务指针：优先旧任务文档路径，其次 TASK 编号。

    新模型的任务事实在 `任务列表/index.md`，没有任务文档；此时返回
    `TASK-001` 这样的编号，比笼统的「见进度记忆」更有用。
    """
    doc = _task_doc_from_text(text)
    if doc:
        return doc
    if not text:
        return None
    match = _TASK_ID_RE.search(text)
    return match.group(0) if match else None


# 过于通用的双字词不作为经验路由的命中依据，避免「设计」「文档」这类词
# 把不相关的路由行也带进来。只影响提示，不参与门禁。
_TRIGGER_STOPWORDS = frozenset((
    "设计", "任务", "文档", "开发", "模块", "接口", "系统", "代码", "测试",
))


def _matches_trigger(cell: str, text: str) -> bool:
    """判断路由表的场景词是否与正文相关（确定性匹配，不做语义推断）。

    先按标点把场景词拆成短语：短语整体出现即命中。中文短语再按相邻两字
    切片（「登录鉴权」→ 登录 / 录鉴 / 鉴权），任一片段出现即命中，用来覆盖
    「登录鉴权」对上「登录验证码」这类部分重合；英文按非字母数字拆词，
    长度至少 3 的词出现即命中。通用的双字词（见 `_TRIGGER_STOPWORDS`）不算
    命中，避免把不相关的路由行带进来。只用于注入提示，不参与任何门禁判断。
    """
    text = text or ""
    for phrase in re.split(r"[、,，;；/]", cell or ""):
        phrase = phrase.strip()
        if not phrase or phrase in _TRIGGER_STOPWORDS:
            continue
        if phrase in text:
            return True
        if re.search(r"[\u4e00-\u9fff]", phrase):
            chars = [ch for ch in phrase if not ch.isspace()]
            for index in range(len(chars) - 1):
                bigram = "".join(chars[index:index + 2])
                if bigram in _TRIGGER_STOPWORDS:
                    continue
                if bigram in text:
                    return True
        else:
            for word in re.split(r"[^A-Za-z0-9_]+", phrase):
                if len(word) >= 3 and word.lower() in text.lower():
                    return True
    return False


def _experience_pointer(project_root: str, config: dict, active_text: str):
    """从经验记忆的主题路由表里找与当前任务相关的章节，返回一行指针。

    路由表第一列是「你正在做 / 遇到」的场景词，按 `、` / `,` / `;` / `/`
    拆分；任一关键词出现在 `active_text` 里即命中。命中后收集「先读」与
    「再深入」两列并去重。读不到经验记忆、没有路由表或没有命中时返回 None，
    调用方据此不插入任何行，保持旧输出不变。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    参数：active_text  —— 进度记忆「正在执行」的正文
    返回：str | None，一行指针；无命中时为 None
    """
    text = doc_common.read_text(memory_path(project_root, config))
    if not text:
        return None
    profile = doc_common.profile(doc_common.language_of(config))
    # 真实标题常带括号说明（「主题路由表（按场景跳转）」），用前缀查找。
    found = doc_lint.find_chapter(text, profile["routing_title"])
    if found is None:
        return None
    body = found[2]
    # 把路由表按空行 / 非表格行切成多个表格块；每块的第一行是表头，跳过。
    tables, block = [], []
    for line in text.split("\n")[body[0] - 1:body[1]]:
        if line.strip().startswith("|"):
            block.append(line)
        elif block:
            tables.append(block)
            block = []
    if block:
        tables.append(block)

    firsts, deeps = [], []
    for table in tables:
        for line in table[1:]:                    # 第一行是表头
            cells = [cell.strip() for cell in line.strip().strip("|").split("|")]
            if len(cells) < 3 or all(set(cell) <= set("-: ") for cell in cells):
                continue
            if not _matches_trigger(cells[0], active_text):
                continue
            for value, bucket in ((cells[1], firsts), (cells[2], deeps)):
                if value and value not in bucket:
                    bucket.append(value)
    if not firsts and not deeps:
        return None
    language = doc_common.language_of(config)
    sep = "、" if language == "zh" else ", "
    return messages.t("hooks.session_start.experience", language,
                      first=sep.join(firsts) or "—",
                      deep=sep.join(deeps) or "—",
                      path=relative(project_root, memory_path(project_root, config)))


def _session_start(project_root: str, config: dict) -> tuple:
    """session-start：注入「恢复工作时先读进度记忆」的提示与「正在执行」摘要。

    第一行固定是提示加进度记忆的相对路径；第二行是指针（用户设定 / 当前
    任务）；其后是经验指针与「正在执行」正文。任务指针只从「正在执行」正文
    提取（`tasks/*.md` 路径或 `TASK-xxx`），不会读到「已执行」里的旧任务。
    正文按 `SESSION_MAX_LINES` /
    `SESSION_MAX_LINE_CHARS` / `SESSION_MAX_TOTAL_CHARS` 截取：跳过开头的
    空行，每行截到 200 个字符，最多 20 行，累计长度（含行间换行与经验指针）
    不超过 1200 个字符。进度记忆不存在、读不出来、没有「正在执行」一章，或
    这一章没有非空行时，只输出第一行。输出以换行结尾。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    返回：tuple，`(0, 输出文本, "")`
    """
    path = progress_path(project_root, config)
    profile = _profile(config)
    language = doc_common.language_of(config)
    # 「正在执行」按剖面取第一个进度章节：中文「正在执行」、英文 "In progress"。
    active_title = profile["progress_chapters"][0]
    lines = [messages.t("hooks.session_start.first", language,
                        path=relative(project_root, path))]
    text = doc_common.read_text(path)
    body = doc_lint.section_body(text, active_title) if text is not None else None
    all_lines = []
    active_text = ""
    if body is not None:
        all_lines = text.split("\n")
        active_text = "\n".join(all_lines[body[0] - 1:body[1]])
    # 第二行是固定指针：用户设定在哪、当前任务在哪。任务指针只看「正在执行」
    # 正文；不能扫整份进度记忆，否则「已执行」里的旧 TASK 会被当成当前任务。
    task = _task_pointer_from_text(active_text) if active_text else None
    lines.append(messages.t(
        "hooks.session_start.pointer", language,
        memory=relative(project_root, memory_path(project_root, config)),
        chapter=profile["experience_chapters"][3],
        task=task or messages.t("hooks.session_start.no_task", language)))
    # 经验指针：按主题路由表匹配当前任务；没有命中就不插入，旧输出保持不变。
    experience = _experience_pointer(project_root, config, active_text) if active_text else None
    if experience:
        experience = experience[:SESSION_MAX_LINE_CHARS]
        lines.append(experience)

    if body is not None:
        selected = []      # 已选中的正文行（已截断）
        # 累计长度包含经验指针；selected 为空时，经验指针后要算一个换行。
        total = len(experience) if experience else 0
        # 经验指针占一行，正文行预算相应减一，保证注入正文总行数 ≤ 20。
        line_budget = SESSION_MAX_LINES - (1 if experience else 0)
        started = False    # 是否已经遇到第一个非空行
        for line in all_lines[body[0] - 1:body[1]]:
            if not started:
                if not line.strip():   # 开头的空行（含只有空白的行）跳过
                    continue
                started = True
            line = line[:SESSION_MAX_LINE_CHARS]
            addition = len(line) + (1 if (selected or experience) else 0)
            if len(selected) >= line_budget or total + addition > SESSION_MAX_TOTAL_CHARS:
                break
            selected.append(line)
            total += addition
        lines.extend(selected)
    return (0, "\n".join(lines) + "\n", "")


def _pre_compact(project_root: str, config: dict) -> tuple:
    """pre-compact：输出压缩前指令，以及三个记忆文件的相对路径。

    第一行是配置里的 `pre_compact_text`（不是字符串时按空串处理）；第二行是
    `记忆文件：<草稿本>、<进度记忆>、<经验记忆>`，三者的顺序固定为草稿本、
    进度记忆、经验记忆，路径都相对项目根、用 / 分隔。输出以换行结尾。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    返回：tuple，`(0, 输出文本, "")`
    """
    text = config.get("pre_compact_text")
    if not isinstance(text, str):
        text = ""
    paths = messages.t(
        "hooks.pre_compact.paths", doc_common.language_of(config),
        draft=relative(project_root, draft_path(project_root, config)),
        progress=relative(project_root, progress_path(project_root, config)),
        memory=relative(project_root, memory_path(project_root, config)))
    return (0, text + "\n" + paths + "\n", "")


def format_finding(finding: dict) -> str:
    """把一条 lint 发现排成一行回给 Claude 的提示。

    有行号时写成 `文件:行 [规则号] 说明`；没有行号（整份文档级发现）时写成
    `文件 [规则号] 说明`。字段缺失时按空串处理，保证始终只占一行、不抛异常。

    参数：finding —— `doc_lint` 返回的一条发现（rule / line / file / message）
    返回：str，一行提示文本（不含换行）
    """
    location = finding.get("file") or ""
    line = finding.get("line")
    if line is not None:
        location = "%s:%d" % (location, line)
    return "%s [%s] %s" % (location, finding.get("rule") or "", finding.get("message") or "")


def _post_tool_file_path(payload: dict) -> str | None:
    """取 post-tool 事件里被修改文件的绝对路径。

    没有 `tool_input.file_path`（或不是非空字符串）时返回 None，调用方放行。
    路径先把反斜杠换成 `/`；相对路径按事件里的 `cwd` 补全（`cwd` 缺失时用
    当前工作目录），最后归一成绝对路径。

    参数：payload —— post-tool 事件字典（用到 `tool_input.file_path`、`cwd`）
    返回：str | None，被修改文件的绝对路径；没有合法路径时为 None
    """
    tool_input = payload.get("tool_input")
    if not isinstance(tool_input, dict):
        return None
    raw = tool_input.get("file_path")
    if not isinstance(raw, str) or not raw:
        return None
    path = normalize_path(raw)
    if not os.path.isabs(path):
        cwd = payload.get("cwd")
        if not isinstance(cwd, str) or not cwd:
            cwd = _cwd()
        path = os.path.join(normalize_path(cwd), path)
    return os.path.normpath(os.path.abspath(path))


def _post_tool_roots(payload: dict, file_path: str) -> tuple | None:
    """求 post-tool 检查用的项目根与配置：先按被改文件的目录解析，再回落状态。

    起点是文件**所在目录**，不看成事件的 `cwd`——Claude 执行过 `cd` 之后
    `cwd` 就不是项目根了，而被改文件一定在它自己的项目里。按起点
    `resolve_project` 拿不到（文件在项目外、配置坏了、钩子被关掉）时，再看
    本会话状态里登记的 `project_root`：从状态回落之前**重新读那个根的配置并
    用 `hooks_enabled` 判一次**，确保钩子被关掉时不会沿这条回落继续工作。

    参数：payload   —— post-tool 事件字典（用到 `session_id`）
    参数：file_path —— 被修改文件的绝对路径
    返回：tuple | None，`(项目根绝对路径, 完整配置)`；两条路都不成立时为 None
    """
    resolved = resolve_project(os.path.dirname(file_path))
    if resolved is not None:
        return resolved
    state = load_state(payload.get("session_id"))
    if state is None:
        return None
    project_root = state.get("project_root")
    if not isinstance(project_root, str) or not project_root:
        return None
    try:
        config = load_config(project_root)
    except ConfigError:
        return None
    if not hooks_enabled(config):
        return None
    return (project_root, config)


def _is_post_tool_target(project_root: str, config: dict, file_path: str) -> bool:
    """判断被改文件是否属于 post-tool 的检查对象。

    只有 `.md` 文件才检查，且必须满足下列之一：在文档根下（被排除项排除的
    文件仍算在文档根下，是否跳过由 `lint_files` 自己处理）；或是项目根的
    `AGENTS.md` / `CLAUDE.md`。其余文件（代码、项目根的其他 Markdown 等）
    一律放行。

    参数：project_root —— 项目根目录
    参数：config       —— 完整配置
    参数：file_path    —— 被修改文件的绝对路径
    返回：bool，需要检查时为 True
    """
    if not file_path.endswith(".md"):
        return False
    if rel_posix(file_path, docs_root(project_root, config)) is not None:
        return True
    return rel_posix(file_path, project_root) in ("AGENTS.md", "CLAUDE.md")


def _post_tool(payload: dict) -> tuple:
    """post-tool：文件写完后立刻做单文档检查，有 error 就回给 Claude。

    六步逻辑（设计 5.8）：
    1) 没有 `file_path` → 放行；路径归一（反斜杠换 `/`、相对路径按 `cwd` 补全）。
    2) 按被改文件所在目录 `resolve_project`；拿不到时回落到本会话状态里的
       `project_root`，回落前重新读配置并确认钩子仍启用。
    3) 不是 `.md`、或既不在文档根下也不是项目根的 `AGENTS.md` / `CLAUDE.md`
       → 放行。
    4) `doc_lint.lint_files` 检查这一个文件，只取级别是 error 的发现（warning
       不报；存量基线由 lint 自己尊重）。
    5) 判断 `unlinked`：文件在文档根下、不是文档根自己的 `index.md`，且发现里
       有一条 I01 的 `file` 等于这个文件的相对路径。
    6) 有 error → 每条一行写到 stderr 并返回 `(2, "", …)`；没有 → 放行。新建
       文档的那条 I01 改用「还没登记到索引」的提醒，不写 `[I01]` 常规格式。

    参数：payload —— post-tool 事件字典（用到 `tool_input.file_path`、`cwd`、
                    `session_id`、`tool_response.type`）
    返回：tuple，`(退出码, 标准输出, 标准错误)`
    """
    file_path = _post_tool_file_path(payload)
    if file_path is None:
        return (0, "", "")
    resolved = _post_tool_roots(payload, file_path)
    if resolved is None:
        return (0, "", "")
    project_root, config = resolved
    if not _is_post_tool_target(project_root, config, file_path):
        return (0, "", "")

    result = doc_lint.lint_files(project_root, [file_path], config)
    errors = [finding for finding in result["findings"]
              if finding.get("level") == "error"]
    if not errors:
        return (0, "", "")

    docs = docs_root(project_root, config)
    rel_docs = rel_posix(file_path, docs)
    rel = relative(project_root, file_path)
    unlinked = (rel_docs is not None and rel_docs != "index.md"
                and any(finding.get("rule") == "I01" and finding.get("file") == rel
                        for finding in errors))
    response = payload.get("tool_response")
    response_type = response.get("type") if isinstance(response, dict) else None

    language = doc_common.language_of(config)
    lines = []
    for finding in errors:
        if (unlinked and finding.get("rule") == "I01"
                and finding.get("file") == rel and response_type == "create"):
            lines.append(messages.t("hooks.new_doc_reminder", language))
        else:
            lines.append(format_finding(finding))
    return (2, "", messages.t("hooks.post_tool_prefix", language) + "\n".join(lines))


def _flow_gaps(project_root: str, config: dict) -> list:
    """如果当前任务用 doc-kit flow 管着，返回产物检查里的错误项。

    Stop 只做只读检查：没有 `.doc-kit/flow.json`、任务找不到、检查内部异常
    都返回空列表，绝不因为 flow 的问题挡住收尾。返回值是
    `doc_flow.check_project` 里 level=error 且 status=fail 的条目。
    """
    try:
        import doc_flow

        flow_state = doc_flow.load_state(project_root)
        if not flow_state:
            return []
        task = doc_flow.discover_task(project_root, config, flow_state.get("task"))
        findings = doc_flow.check_project(project_root, config, flow_state, task)
        return [item for item in findings
                if item["level"] == "error" and item["status"] == "fail"]
    except Exception:
        # 检查本身出错不能改变 Stop 的放行/拦截结果：返回空，按没有缺口处理。
        return []


def _flow_gap_text(project_root: str, config: dict, gaps: list) -> str:
    """把 flow 缺口渲染成给用户看的一段文字；普通路径用相对项目根。"""
    items = []
    for item in gaps:
        path = item.get("path") or ""
        if path:
            path = relative(project_root, os.path.join(project_root, path)) or path
        items.append("  - %s：%s %s" % (item["id"], item["hint"], path))
    return messages.t("hooks.stop.flow_gaps", doc_common.language_of(config),
                      count=len(gaps), items="\n".join(items))


def _stop(payload: dict) -> tuple:
    """stop：轮次收尾时的进度守卫（设计 5.8 的八步）。

    输入只有 `session_id`，项目根与配置都从本轮状态里取（Claude Code 的
    Stop 事件不带 `cwd`）。八步：
    1) 没有开放的轮次 → 放行。
    2) 状态里的 `project_root` 读不出配置（ConfigError、字段缺失），或钩子
       已关闭 → 放行并关闭轮次。
    3) `guard.scope == "off"` → 放行并关闭轮次。
    4) 处于临时模式 → 记下 `temp_released_at = now` 并保存、放行，**不关闭**
       轮次（临时模式靠它延续）。
    5) `changed_set` 为空 → 放行并关闭轮次。
    6) 进度记忆存在且修改时间不早于 `turn_start`（用 `>=`：粗粒度文件系统上
       同一秒内写入会相等）→ 放行并关闭轮次。
    7) 本轮已拦截过 `guard.max_blocks` 次 → 关闭轮次，输出一条 `systemMessage`
       告诉用户还有 N 个文件没同步。
    8) 否则拦截：`blocks` 加一并保存，输出 `{"decision": "block", "reason": …}`；
       退出码仍是 0（拦截不是错误）。

    参数：payload —— Stop 事件字典（用到 `session_id`）
    返回：tuple，`(退出码, 标准输出, 标准错误)`；拦截时标准输出是 JSON 文本
    """
    session_id = payload.get("session_id")
    state = load_state(session_id)
    if state is None:
        return (0, "", "")

    project_root = state.get("project_root")
    config = None
    if isinstance(project_root, str) and project_root:
        try:
            config = load_config(project_root)
        except ConfigError:
            config = None
    if config is None or not hooks_enabled(config):
        close_turn(session_id)
        return (0, "", "")

    guard = _guard_dict(config)
    if _guard_scope(guard) == "off":
        close_turn(session_id)
        return (0, "", "")

    now = _now()
    if state.get("temp_mode"):
        state["temp_released_at"] = now
        save_state(state)
        return (0, "", "")

    changed = changed_set(project_root, state, config)
    if not changed:
        close_turn(session_id)
        return (0, "", "")

    # 当前任务若由 doc-kit flow 管着，顺带做一次只读的产物检查；缺口写进
    # 拦截原因或收尾提示，不新增阻断类型。
    flow_gaps = _flow_gaps(project_root, config)
    flow_text = _flow_gap_text(project_root, config, flow_gaps) if flow_gaps else ""

    turn_start = state.get("turn_start")
    try:
        progress_mtime = os.path.getmtime(progress_path(project_root, config))
    except OSError:
        progress_mtime = None
    if (progress_mtime is not None
            and isinstance(turn_start, (int, float)) and not isinstance(turn_start, bool)
            and progress_mtime >= turn_start):
        close_turn(session_id)
        if flow_text:
            return (0, json.dumps({"systemMessage": flow_text}, ensure_ascii=False), "")
        return (0, "", "")

    max_blocks = guard.get("max_blocks", 1)
    if not isinstance(max_blocks, int) or isinstance(max_blocks, bool) or max_blocks < 1:
        max_blocks = 1
    blocks = state.get("blocks")
    if not isinstance(blocks, int) or isinstance(blocks, bool) or blocks < 0:
        blocks = 0
    if blocks >= max_blocks:
        close_turn(session_id)
        text = messages.t("hooks.stop.max_blocks",
                          doc_common.language_of(config), count=len(changed))
        if flow_text:
            text = text + "\n\n" + flow_text
        return (0, json.dumps({"systemMessage": text}, ensure_ascii=False), "")

    state["blocks"] = blocks + 1
    save_state(state)
    decision = {"decision": "block", "reason": _block_reason(
        project_root, changed, doc_common.language_of(config), flow_gaps)}
    return (0, json.dumps(decision, ensure_ascii=False), "")


def _update_open_turns(temp_mode: bool) -> int:
    """把状态目录里全部可读的轮次状态切到指定临时模式，并统计改写个数。

    直接遍历状态目录下所有 `.json` 文件，不区分 `session_id`——同一项目
    同时开多个会话时，人工执行一次 `skip-once` 就是把它们全部放过。
    每份文件按 UTF-8 读成 JSON：读不出、解码失败、不是 JSON、顶层不是对象
    的一律跳过，不计数。可读的就在原字典上改字段，然后写回**这个文件的
    原路径**——不用 `save_state`，因为它按 `state["session_id"]` 重新求路径，
    而 `session_id` 缺失时那份状态根本写不回去。

    `temp_mode` 为 True 时（skip-once）同时把 `temp_released_at` 清回 None，
    让后续的 stop 放行时重新记录放行时间、延续临时模式；为 False 时
    （guard-on）只把 `temp_mode` 置 False，其余字段原样保留。

    写回失败（权限、磁盘满等）的文件跳过，不计入返回值——钩子辅助命令的
    失败不能抛异常。

    参数：temp_mode —— 要写入的临时模式取值；True 表示跳过进度守卫，
                      False 表示恢复进度守卫
    返回：int，实际成功改写的状态文件个数
    """
    directory = state_dir()
    try:
        names = os.listdir(directory)
    except OSError:
        return 0
    count = 0
    for name in names:
        if not name.endswith(_STATE_SUFFIX):
            continue
        path = os.path.join(directory, name)
        try:
            with open(path, "r", encoding="utf-8") as fh:
                data = json.load(fh)
        except (OSError, ValueError):
            continue
        if not isinstance(data, dict):
            continue
        data["temp_mode"] = temp_mode
        if temp_mode:
            data["temp_released_at"] = None
        try:
            with open(path, "w", encoding="utf-8", newline="\n") as fh:
                json.dump(data, fh, ensure_ascii=False)
        except OSError:
            continue
        count += 1
    return count


def _set_temp_mode(temp_mode: bool) -> tuple:
    """skip-once / guard-on 的公共实现：切换全部开放轮次的临时模式并输出结果。

    一个状态文件都没改写（状态目录不存在，或里面没有可读的轮次状态）时，
    输出 `NO_OPEN_TURNS`；否则按 `temp_mode` 选择提示模板，填入改写个数。

    参数：temp_mode —— True 表示 skip-once，False 表示 guard-on
    返回：tuple，`(0, 提示文本, "")`；退出码恒为 0
    """
    count = _update_open_turns(temp_mode)
    # 这两条是人工命令，输入里没有配置；按当前目录解析项目来取语言，
    # 解析不到（不在项目里、配置坏了）时用默认语言。
    resolved = resolve_project(_cwd())
    language = doc_common.language_of(resolved[1]) if resolved else doc_common.DEFAULT_LANGUAGE
    if count == 0:
        return (0, messages.t("hooks.no_open_turns", language), "")
    key = "hooks.skip_once" if temp_mode else "hooks.guard_on"
    return (0, messages.t(key, language, count=count), "")


def handle(name: str, payload: dict) -> tuple:
    """所有子命令的统一入口。

    先清理过期的状态文件（每次运行都顺手做），再按子命令分发。`session-start`、
    `pre-compact` 与 `prompt-submit` 先 `resolve_project`：找不到项目根、配置
    坏掉或钩子已关闭时放行。`post-tool` 自己按被改文件解析项目根（见
    `_post_tool`）；`stop` 自己从轮次状态取项目根（见 `_stop`），是唯一会输出
    拦截 JSON 的子命令。`post-tool` 返回 2；`session-start` / `pre-compact` /
    `prompt-submit` 输出上下文或提醒；`skip-once` / `guard-on` 切换状态目录
    里全部开放轮次的临时模式并输出个数。

    参数：name    —— 子命令名（调用方保证在 `SUBCOMMANDS` 里）
    参数：payload —— 事件 JSON 解析出的字典（不需要输入的子命令传空字典）
    返回：tuple，`(退出码, 标准输出, 标准错误)`
    """
    cleanup_old_states(_now())
    if name == "selftest":
        return _selftest()
    if name == "post-tool":
        return _post_tool(payload)
    if name == "stop":
        return _stop(payload)
    if name == "skip-once":
        return _set_temp_mode(True)
    if name == "guard-on":
        return _set_temp_mode(False)
    if name in ("session-start", "pre-compact", "prompt-submit"):
        start = payload.get("cwd") or _cwd()
        resolved = resolve_project(start)
        if resolved is None:
            return (0, "", "")
        project_root, config = resolved
        if name == "session-start":
            return _session_start(project_root, config)
        if name == "pre-compact":
            return _pre_compact(project_root, config)
        return _prompt_submit(project_root, config, payload)
    return (0, "", "")


# 读标准输入的最长等待（秒）。Claude Code 正常情况下会写入事件 JSON 后立即
# 关闭管道；但个别版本 / 包装脚本会让写端一直开着，直接 read() 会卡到钩子
# 超时（默认 10 秒）。超时按「没有输入」处理，静默放行。
STDIN_TIMEOUT_SECONDS = 2.0


def _read_stdin_payload(timeout: float = STDIN_TIMEOUT_SECONDS) -> dict | None:
    """读取标准输入并解析成事件字典；超时当作「没有输入」。

    流上有 `buffer` 属性时先读 bytes 再按 UTF-8 解码（Windows 管道默认是
    本地代码页，必须显式解码）；没有（测试里的 `StringIO`）就直接读文本。
    读操作放在守护线程里，最多等 `timeout` 秒：写端不关闭时立即返回 None，
    不让钩子拖到框架的超时时间。以下情况返回 None，由调用方放行：超时、
    读到空内容、解码失败、不是 JSON、顶层不是对象。

    参数：timeout —— 等待标准输入的最长秒数（测试可调小）
    返回：dict | None，事件字典；不可用时为 None
    """
    collected = {}

    def reader():
        """在后台线程里读完整个标准输入，结果放进 collected。"""
        try:
            stream = sys.stdin
            buffer = getattr(stream, "buffer", None)
            if buffer is not None:
                raw = buffer.read()
                collected["text"] = raw.decode("utf-8")
            else:
                collected["text"] = stream.read()
        except Exception:
            collected["failed"] = True

    worker = threading.Thread(target=reader, daemon=True)
    worker.start()
    worker.join(timeout)
    if worker.is_alive() or collected.get("failed"):
        return None
    text = collected.get("text") or ""
    if not text.strip():
        return None
    try:
        data = json.loads(text)
    except ValueError:
        return None
    return data if isinstance(data, dict) else None


def _write_stream(stream, text: str) -> None:
    """按 UTF-8 把文本写到标准输出 / 标准错误。

    流上有 `buffer` 属性时写编码后的 bytes，没有（测试里的 `StringIO`）时
    直接写文本。空文本什么都不写。

    参数：stream —— `sys.stdout` 或 `sys.stderr`
    参数：text   —— 要写出的文本
    """
    if not text:
        return
    buffer = getattr(stream, "buffer", None)
    if buffer is not None:
        buffer.write(text.encode("utf-8"))
        buffer.flush()
    else:
        stream.write(text)
        stream.flush()


def _usage() -> str:
    """命令行用法提示（一行）。

    返回：str，列出全部子命令的用法文本（以换行结尾）
    """
    return messages.t("hooks.cli.usage", doc_common.DEFAULT_LANGUAGE,
                      commands=" / ".join(SUBCOMMANDS)) + "\n"


def main(argv=None) -> int:
    """命令行入口：解析子命令与标准输入，调用 `handle`，写出结果。

    行为：
    - 第一个参数不在 `SUBCOMMANDS` 里（含没有参数）→ stderr 写一行用法，返回 2。
    - `selftest`、`skip-once`、`guard-on` 不读标准输入；其余子命令读，读不到
      或不是合法事件字典时返回 0（放行）。
    - 调用 `handle()` 期间的任何异常 → 返回 0；`DOC_KIT_DEBUG=1` 时把
      traceback 写到 stderr。

    参数：argv —— 参数列表（不含程序名）；None 时用 `sys.argv[1:]`
    返回：int，退出码 0（放行 / 自检成功）或 2（用法错误）
    """
    if argv is None:
        argv = sys.argv[1:]
    argv = list(argv)
    try:
        if not argv or argv[0] not in SUBCOMMANDS:
            _write_stream(sys.stderr, _usage())
            return 2
        name = argv[0]
        if name in ("selftest", "skip-once", "guard-on"):
            payload = {}
        else:
            payload = _read_stdin_payload()
            if payload is None:
                return 0
        code, out, err = handle(name, payload)
        _write_stream(sys.stdout, out)
        _write_stream(sys.stderr, err)
        return code
    except Exception:
        # 连 stderr 都不可写（pythonw、已关闭的管道等）时也不能让异常逃出，
        # 否则进程会以非 0 退出，违背「最外层永远放行」的约束。
        try:
            if (os.environ.get(DEBUG_ENV) or "").strip() == "1":
                _write_stream(sys.stderr, traceback.format_exc())
        except Exception:
            pass
        return 0


if __name__ == "__main__":
    sys.exit(main())
