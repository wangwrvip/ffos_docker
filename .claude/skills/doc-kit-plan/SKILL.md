---
name: doc-kit-plan
description: 用于要把任务与实施计划连起来的时候：用户说「写实施计划」「把任务拆成计划」「导入计划」「计划关联任务」「plan」。
---

# doc-kit-plan

在任务 ↔ 实施计划之间建立双向链接并登记索引；不替代 `superpowers:writing-plans`。

文档路径相对文档根；项目根文件（`AGENTS.md`、`CLAUDE.md`、`tools/doc_kit/…`）按项目根写全。

## 什么时候用 / 什么时候不用

用：用户说「写实施计划」「把任务拆成计划」「导入计划」「计划关联任务」「plan」。
不用：需求澄清（`superpowers:brainstorming`）；只登记任务（`doc-kit-task`）；恢复进度（`doc-kit-resume`）。

## 流程

1. 判断方向：任务→计划，还是计划→任务；两者都缺先登记任务。需求不清先走 `superpowers:brainstorming`。
2. 任务→计划：读 `任务列表/index.md` 的任务行；用 `superpowers:writing-plans` 写计划，落在项目约定的计划目录（默认 `任务列表/plans/TASK-xxx.md`）；头部写 TASK 链接与 Spec 路径，并把计划路径写入导航行「文档」列。
3. 计划→任务：导航表新增 `TASK-xxx` 行，把工作项写进需求/设计/用例/审核列（没有写 `—`）；计划头部写回任务编号，同一份计划不重复登记。
4. 核对双向链接：导航行 ↔ 计划头部的编号与标题一致；不复制计划正文到任务行。

## 产出

- 一份计划（或一行任务）+ 双向链接 + 索引登记。

## 常见错误

- 跳过 brainstorming 写计划；两边各写一份步骤；同一计划重复导入；只改一边链接。

## 不做的事

- 不替代 `superpowers:writing-plans`；不替用户做需求取舍；不自动提交 git。
