---
name: doc-kit-release
description: 用于要走发版流程的时候：用户说「发版」「发布新版本」「升版本号」「写更新说明」「打 tag」「release」。
---

# doc-kit-release

把一个版本按门禁发布：判断是否升版本、写更新说明、跑检查、确认后打 tag。

文档路径相对文档根；项目根文件（`AGENTS.md`、`CLAUDE.md`、`tools/doc_kit/…`）按项目根写全。

## 什么时候用 / 什么时候不用

用：用户说「发版」「发布新版本」「升版本号」「写更新说明」「打 tag」「release」。
不用：只改文档或测试示例（不升版本）；还没跑完检查（先修到绿）。

## 流程

1. 判断是否该升版本：只有应用代码或配置变化才升；版本唯一来源是 `VERSION`；升不升、升多少先问用户，一次提交内只升一次。
2. 更新 `CHANGELOG.md`：把 Unreleased 归到新版本号下，写清做了什么、为什么、验证结果。
3. 跑门槛：全量测试、`doc_lint.py`、`doc_symbols.py`，打包（如 `pip wheel . -w /tmp/dockit-dist --no-deps`）并核对产物。
4. 核对清单：工作区干净、CI 在目标提交全绿、README 与设计文档同步。
5. 确认后才打 tag（`v<版本>` 与 `VERSION` 一致）；push 分支、push tag、创建 Release 每一步都单独征得用户同意；`.github/workflows/release.yml` 会在 tag 上校验并构建。
6. 收尾用 `doc-kit-sync` 记录版本、tag、Release 与验证结果。

## 产出

- 升过版本的 `VERSION` 与 `CHANGELOG.md` 条目、门禁结果、用户确认后的 tag / Release。

## 常见错误

- 文档改完顺手升版本；先打 tag 再补 CHANGELOG；产物版本没核对；跳过失败测试；把 push 与打 tag 合并为一次确认。

## 不做的事

- 不自动提交、不自动打 tag、不自动 push 或创建 Release；不替用户决定版本号。
