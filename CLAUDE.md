<!-- doc-kit:claude begin -->
@AGENTS.md

> 上面一行把 `AGENTS.md` 的规则引进本文件；这个块由 doc-kit 维护，安装后不再改动。下面是这个项目自己的补充内容。
<!-- doc-kit:claude end -->

# ffos_app_docker

本文件只放这个项目的补充内容。通用规则在 `AGENTS.md`，不要在这里重复。

## 构建与测试速查

- `make build`：构建 `bin/server`（`CGO_ENABLED=0 go build -trimpath -o bin/server ./server`）
- `make test`：`CGO_ENABLED=0 go test ./...`
- `make pack`：打包 `.opkg`（先 `make build`，否则脚本拒绝占位 `bin/server`）
- `make clean`：清除 `bin` 与 `dist`
- 文档自检：`python3 tools/doc_kit/doc_lint.py`；符号校验：`python3 tools/doc_kit/doc_symbols.py`

## 架构速览

- 独立的 Go 服务应用模板（Go 1.22，仅标准库，不引用 ffos 内部 Go 包），只依赖 ffos 公开应用契约。
- `server/main.go`：HTTP 服务入口；监听 `FFOS_APP_SOCKET`（Unix socket）或 `127.0.0.1:$FFOS_APP_PORT`（默认 `18090`）；`/api/hello` 返回身份头，其余路径由 `ui/` 提供静态资源。
- `ui/`：静态前端页面（`index.html`、`app.js`）；通过相对路径请求 `api/hello` 并与宿主用 `postMessage`（`v: 1`）交互，消息类型如 `ffos:context`、`ffos:window.setTitle`、`ffos:notify`。
- `manifest.json` + `icon.svg`：应用清单与桌面图标（`version` 为版本号）。
- `scripts/pack-app.sh`：只把运行时白名单（`manifest.json`、`icon.svg`、`bin/server`、`ui/`，以及存在时的 `app-key.json`）打成 `.opkg`（tar.gz），源码/文档/工具/脚本/本机凭据不进入安装包。
- `bin/server`：初始占位脚本，执行 `make build` 后覆盖为真实二进制。
- 文档根：`docs/开发文档/`（概要设计、规范、测试记录、记忆等）。

## 最容易违反的硬约束

- 服务只监听 `FFOS_APP_SOCKET` 或 `127.0.0.1:$FFOS_APP_PORT`，禁止绑定公网地址。
- 前端资源与应用自身 API 请求必须使用相对路径（如 `./app.js`、`api/hello`），禁止以 `/` 开头；ffos 平台 API（`/api/v1/auth/me`、`/api/v1/docker/settings`）是同源根路径的明确例外。
- 工作目录按应用安装目录对待，读取前端文件用相对路径；应用数据写入 `FFOS_APP_DATA_DIR`、配置写入 `FFOS_APP_CONFIG_DIR`，不得写程序目录。
- `bin/server` 仍是占位脚本、缺少 `bin/server` 或缺少 `ui/` 时 `make pack` 会拒绝打包，打包前必须先 `make build` 与 `make web-build`。
- 不依赖 ffos 内部 Go 包；`go.mod` 只保留标准库。
- 平台私钥不得提交到仓库；`app-key.json` 按需由平台方签发后放置，缺失时 `validate`/`pack` 可通过但安装返回 403 `APP_KEY_INVALID`。
