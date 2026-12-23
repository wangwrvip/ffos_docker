---
name: doc-kit-init
description: 用于刚装好文档套件、在一个项目里第一次使用的时候：初始化文档套件、填写项目约定。
---

# doc-kit-init

新装套件后在项目里第一次使用：按仓库证据访谈 4 问，填写项目约定、`CLAUDE.md` 项目补充区、符号规则表与存量基线；不替项目写业务内容。

文档路径相对文档根；项目根文件（`AGENTS.md`、`CLAUDE.md`、`tools/doc_kit/…`）按项目根写全。

## 什么时候用 / 什么时候不用

用：安装后首次使用；用户说「初始化文档套件 / 填写项目约定」。
不用：需求澄清（改用 `superpowers:brainstorming`）；日常任务（`doc-kit-task`）。

## 流程

1. **看仓库证据**：判断项目平台（Linux/bash 或 Windows/PowerShell）、构建与测试命令、设计文档现状、历史工作记录（`docs/superpowers/`、任务/计划）是否已有。
2. **分两轮、每轮最多 4 问**（4 问内确认）：只问仓库证据无法确定的事项；优先让用户用选择项确认；不替项目写答案。
3. **写约定区**：用户确认后填 `AGENTS.md` 项目约定区（去掉 `<!-- TODO(doc-init) -->待填写`；写明新任务是否先走 `superpowers:brainstorming`；平台规范按实际系统；核对架构速览与硬约束）与 `CLAUDE.md` 项目补充区；通用核心块不动。
4. **符号规则表**：把文档声明的关键符号写入 `tools/doc_kit/doc_symbols.json`，跑 `python3 tools/doc_kit/doc_symbols.py` 确认。
5. **存量基线**：项目已有不合规文档时，经用户确认后运行 `python3 tools/doc_kit/doc_lint.py --write-baseline` 记录基线；不是无脑清空。
6. 自检 `doc_lint.py` 后汇报填写内容与遗留项。

## 产出

- 约定区、`CLAUDE.md` 补充区、符号规则表、存量基线。

## 常见错误

- 只问不查证据；一次问超过 4 个问题或替项目拍板；把平台预设原样保留。
- 未确认就写基线；漏掉「新任务工作方式」。

## 不做的事

- 不替项目写业务正文；不自动提交 git。
