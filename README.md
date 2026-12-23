# ffos 独立应用模板

这是一个可在 ffos 仓库之外独立开发、构建、测试、打包的 Go 服务应用工程模板。
它只依赖 ffos 公开应用契约（`manifest.json`、`.opkg`、环境变量、统一网关与 Host Bridge），
不引用 ffos 内部 Go 包。

## 复制使用

```bash
cp -r app-template ~/my-ffos-app
cd ~/my-ffos-app
```

然后把 `manifest.json` 中的 `id`/`name`、`go.mod` 模块名与 `Makefile` 的 `APP_ID` 改成自己的值。
也可以直接使用 CLI 生成工程：

```bash
ffos-app init myapp --id com.example.myapp --name "My App" --kind service
```

## 目录结构

```text
.
├─ go.mod                  # 独立 Go module（仅标准库）
├─ manifest.json           # 应用清单 schemaVersion 1
├─ icon.svg                # 桌面图标
├─ ui/                     # 前端页面，使用相对路径加载资源
├─ server/                 # Go 服务入口（监听 Unix socket 或 127.0.0.1 端口）
├─ Makefile                # build / test / pack / clean
├─ scripts/pack-app.sh     # 独立打包脚本，不依赖 ffos 仓库
└─ app-key.json            # 平台方签发后放入应用根目录（模板不预置）
```

## 构建与测试

```bash
make test     # go test ./...
make build    # 生成 bin/server
```

`bin/server` 初始是占位脚本，执行 `make build` 后会被真实二进制覆盖；
`pack` 会拒绝打包仍是占位脚本的工程。

## 本地调试（ffos-app dev）

```bash
ffos-app dev . --listen 127.0.0.1:18090
# 浏览器访问 http://127.0.0.1:18090/apps/com.example.app/
```

`dev` 会：

1. 校验应用目录；
2. 启动 `bin/server`，注入 `FFOS_APP_ID`、`FFOS_APP_DATA_DIR`（默认 `.ffos-dev/data`）、
   `FFOS_APP_CONFIG_DIR`（默认 `.ffos-dev/config`）、`FFOS_APP_SOCKET`（默认 `.ffos-dev/run/app.sock`），
   或 TCP 模式下注入 `FFOS_APP_PORT`；
3. 把 `/apps/<id>/*` 代理到上游（剥离前缀、保留 query），清洗客户端 `Cookie`/`X-Ffos-*`/`X-Forwarded-*`/`Forwarded`，
   注入模拟身份头 `X-Ffos-User-Id`、`X-Ffos-User`、`X-Ffos-Role`、`X-Ffos-App-Id` 与 `X-Forwarded-Prefix`；
4. 支持 HTTP 与 WebSocket；上游不可用返回 502 JSON 错误信封；Ctrl-C 退出并清理子进程与运行目录。

`ffos-app dev` 不做登录/CSRF 校验，仅限本机开发调试，不能用于生产。

## 应用授权 key（app-key.json）

ffos 安装应用时必须校验开发者向平台方申请的应用授权 key：`app-key.json`
由平台方用离线保管的 Ed25519 私钥签发，绑定 `manifest.json` 的 `id` 与 `name`。
模板本身不预置 `app-key.json`，也不包含任何平台私钥。

```bash
# 平台方初始化平台密钥对（只做一次；私钥 0600 离线保管）
ffos-app keygen --private /root/ffos-platform.key --public /root/ffos-platform.pub
# 将标准输出中的 app_public_key = "..." 行写入 ffos 的 /etc/ffos/config.toml 并重启

# 开发者提交 manifest（id + name）申请后，平台方一条命令签发（无需应用目录或 manifest 文件）
ffos-app sign --key /root/ffos-platform.key --id <manifest.id> --name "<manifest.name>" --out /root/ffos-platform
# --out 传目录：输出 <目录>/<manifest.id>/app-key.json，目录不存在自动创建
# 不传 --out：当前目录生成 app-key.json；也可传以 .json 结尾的具体文件路径
# 同时追加/更新私钥同目录授权列表 app-key-list.json（可用 --list 覆盖）；--manifest 模式仍兼容
# 开发者将 app-key.json 放到应用工程根目录，再校验与打包
ffos-app validate .
make pack
```

- 一个应用一枚 key，绑定 `manifest.id + manifest.name`（逐字节匹配）；同一 `id/name`
  的不同 `version` 共用原 key，修改 `id` 或 `name` 后必须重新申请签发。
- `app-key.json` 是公开签名文件，可按需随工程版本管理；**平台私钥绝不能提交到仓库或发给开发者**。
- 平台方每次签发会把公开记录（`appId`、`appName`、`alg`、`keyFile`、`authorizedAt`、`signature`）追加/更新到 `app-key-list.json`（默认平台私钥同目录，同一 `appId+appName` 原地更新），便于集中查看已授权应用。
- 缺失 `app-key.json` 仍可通过 `ffos-app validate` 与 `make pack`（方便开发期），但上传到
  ffos 安装时会返回 403 `APP_KEY_INVALID`；ffos 未配置 `app_public_key` 时安装返回 403
  `APP_KEY_UNCONFIGURED`。
- 授权只校验安装准入与 `id/name` 绑定，不对包内容签名；持有同 `id/name` 合法 key 的包替换不在本期防护范围。

## 打包与安装

```bash
make pack
# 等价于：ffos-app pack . dist/com.example.app.opkg
ffos-app validate .
```

把生成的 `.opkg` 上传到 ffos 应用中心安装，安装后访问 `/apps/<id>/`。
`pack` 会把应用根目录的 `app-key.json` 原样打入包根；打包自动排除 `.git/`、`node_modules/`、`dist/`、`.ffos-dev/`、`*.opkg`。

静态应用（无 `server` 与 `service`）可直接用 `ui/` 目录实现页面：

```bash
ffos-app init mystatic --id com.example.static --name "Static App" --kind static
```

## 对接约定

- 服务应用只监听 `FFOS_APP_SOCKET`（Unix socket）或 `127.0.0.1:$FFOS_APP_PORT`，不要绑定公网地址。
- 工作目录是应用安装目录；读取前端文件请使用相对路径（如 `./ui/index.html`）。
- 页面与接口位于 `/apps/<id>/` 子路径下，前端资源与 API 请求必须使用相对路径。
- Host Bridge 消息（postMessage，`v: 1`）：
  - `ffos:context`（应用 → 桌面，请求上下文）；
  - `ffos:window.setTitle`、`ffos:notify`、`ffos:resize`、`ffos:open`（应用 → 桌面）。
- 应用数据写入 `FFOS_APP_DATA_DIR`，配置写入 `FFOS_APP_CONFIG_DIR`，不要写入程序目录。

## 常见错误

| 现象 | 处理 |
| --- | --- |
| `validate` 报 `ui/index.html` 缺失 | 静态应用必须有 `ui/index.html` |
| `validate` 报 `service.command[0]` 不可执行 | 先执行 `make build`，并保持 `bin/server` 可执行权限 |
| `pack` 报未构建占位脚本 | 先执行 `make build` |
| 安装返回 403 `APP_KEY_INVALID` | 应用到平台方申请并签发 `app-key.json`，放到工程根后重新打包；确认 `appId/appName` 与 manifest 一致 |
| 安装返回 403 `APP_KEY_UNCONFIGURED` | ffos 未配置 `app_public_key`，让平台管理员用 `ffos-app keygen` 生成并写入配置后重启 |
| 页面样式/脚本/接口 404 | 使用相对路径（`./app.js`、`api/hello`），不要以 `/` 开头 |
| 上游 502 | 检查 `bin/server` 是否构建成功、日志是否有监听失败 |
