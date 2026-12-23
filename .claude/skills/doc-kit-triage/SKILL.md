---
name: doc-kit-triage
description: 用于要分流文档自检发现的时候：用户说「分流 lint 发现」「哪些要修」「处理基线」「存量问题怎么办」「triage」。
---

# doc-kit-triage

把 `doc_lint.py` 的发现分拣为「修 / 接受 / 基线」，并更新基线；不替用户决定取舍。

文档路径相对文档根；项目根文件（`AGENTS.md`、`CLAUDE.md`、`tools/doc_kit/…`）按项目根写全。

## 什么时候用 / 什么时候不用

用：用户说「分流 lint 发现」「哪些要修」「处理基线」「存量问题怎么办」「triage」。
不用：直接修代码（按 `doc-kit-check`）；走发版（`doc-kit-release`）。

## 流程

1. 运行 `python3 tools/doc_kit/doc_lint.py`（必要时 `--json`）拿到全部发现，按规则号与文件归类。
2. 逐条给出建议：本任务修 / 接受 / 写入基线并说明理由与影响；批量同类说明规则。
3. 用户确认后，只修确认要修的；确认要接受的用 `python3 tools/doc_kit/doc_lint.py --write-baseline` 写基线，并复查全量 lint 只剩被接受项。
4. 汇报分流表与复查结果。

## 产出

- 分流表（修 / 接受 / 基线）+ 基线更新与复查结果。

## 常见错误

- 替用户决定接受哪些发现；不说明理由就写基线；修了一半不复查。

## 不做的事

- 不替用户决定修不修；不自动提交 git。
