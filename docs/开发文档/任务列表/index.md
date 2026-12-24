# 任务列表

| 属性 | 值 |
| --- | --- |
| 当前版本 | 0.1.0 |
| 更新日期 | 2026-12-23 |

## 命名与证据目录

- 任务编号全局递增，至少三位补零，例如 `TASK-001`（超过 999 自然变成四位，如 `TASK-1000`）。
- 导航表「档位」列取 `tweak`（简单任务）/ `native`（常规功能：REQ + 设计 + 审核）/
  `full`（复杂任务，完整追溯）/ `hotfix`（bug 修复：错误修正文档 + 回归证据）；
  缺该列或空单元格按 `full` 处理。
- `记忆/进度记忆.md` 是任务总账：当前任务、计划与已完成记录都写在那里。
- 本文件只做导航：登记编号、标题、关联需求 / 设计 / 用例 / 审核与状态，不复制任务内容。
- 任务证据放在 `docs/开发文档/任务列表/res/TASK-<序号>/`。
- 复杂任务可选建计划文档 `plans/TASK-<序号>.md`，只放计划与决策，默认不建。
- 已完成任务早于 90 天或主表超过 100 条时，把最旧已完成任务移到 `归档/<年份>.md`
  （阈值见 `tools/doc_kit/config.json` 的 `limits.task_archive_days` / `task_archive_keep`）；
  `flow close` 与 `doc-kit flow archive --apply` 会自动归档，AI 检测到 lint I03 提醒后
  自行执行，无需用户输入命令。`doc-kit flow task show|list|search` 会跨主表与归档查询。

## 任务导航

新增任务时在总表补一行；三种视图保持链接一致。

| 编号 | 标题 | 需求 | 设计 | 用例 | 审核 | 模块 | 状态 | 档位 | 文档 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| TASK-001 | ffos Docker 管理应用 | 需求分析/REQ-001-ffos-docker-manager.md | 详细设计/docker/README.md | 详细设计/测试设计/用例/docker.md | 规范/文档审核报告_20261223.md | docker | 已完成 | full | [plans/TASK-001.md](plans/TASK-001.md) |
| TASK-002 | 容器页操作对齐飞牛（打开链接、Shell 等） | 需求分析/REQ-002-container-actions.md | 详细设计/docker/README.md | 详细设计/测试设计/用例/docker.md | 规范/文档审核报告_20261223_TASK-002.md | docker | 已完成 | native | — |

关联列写相对文档根的纯文本路径；没有的写 `—`。若用 Markdown 链接，链接按本文件所在目录解析，用 `../` 指回文档根。纯重构 / 杂务的需求列写 `—`。

### 按实施顺序

| 编号 | 标题 | 状态 | 文档链接 |
| --- | --- | --- | --- |
| TASK-001 | ffos Docker 管理应用 | 已完成 | 详细设计/docker/README.md |
| TASK-002 | 容器页操作对齐飞牛（打开链接、Shell 等） | 已完成 | 详细设计/docker/README.md |

### 按模块

| 模块 | 编号 | 标题 | 状态 |
| --- | --- | --- | --- |
| docker | TASK-001 | ffos Docker 管理应用 | 已完成 |
| docker | TASK-002 | 容器页操作对齐飞牛（打开链接、Shell 等） | 已完成 |

### 按阶段

| 阶段 | 编号 | 标题 | 状态 |
| --- | --- | --- | --- |
| 设计 | TASK-001 | ffos Docker 管理应用 | 已完成 |
| 设计 | TASK-002 | 容器页操作对齐飞牛（打开链接、Shell 等） | 已完成 |
