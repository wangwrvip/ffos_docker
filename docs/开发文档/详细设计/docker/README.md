# docker 模块详细设计

更新日期：2026-12-23

## 模块概述

本模块为 ffos 提供 Docker 管理能力，由两部分组成：

- **本仓 `ffos_docker`（独立应用）**：Vue 3 + TypeScript + Vite 前端（源码 `frontend/`，构建产物 `ui/`）与 Go 后端（`server/`），打包为 `.opkg`，以独立服务应用运行在 ffos 中，负责容器、镜像、Compose 项目、网络管理与 Docker 信息展示。
- **ffos 主仓配套扩展**：manifest 权限声明（`permissions: ["docker"]`）与安装/systemd 单元支持；管理员 Docker daemon 设置 API（读写 `/etc/docker/daemon.json`、重启 `docker.service`）。

权限分层：应用后端以专用用户运行，经 ffos 授予的 `docker` 组访问 `/var/run/docker.sock` 完成容器/镜像/网络/Compose 操作；需要 root 的 daemon 配置由 ffos 主进程执行。

## 职责与边界

负责：

- 应用清单（`com.ffos.docker`，`schemaVersion: 2`，`permissions: ["docker"]`）、打包与本地调试。
- 打包：`make pack` 依赖前端构建产物 `ui/` 与 Go 后端 `bin/server`，生成 `dist/com.ffos.docker.opkg`；脚本只打包运行时白名单 `manifest.json`、`icon.svg`、`bin/server`、`ui/`（`ui/index.html`、`ui/assets/*`），以及存在时的 `app-key.json`；`frontend/`、`server/`、`docs/`、`tools/`、`scripts/`、`Makefile`、`go.mod`/`go.sum`、`README.md`、`CLAUDE.md`、`AGENTS.md` 与本机凭据 `fnos.host` 等不入包；缺少 `bin/server`、`bin/server` 仍为占位脚本或缺少 `ui/` 时拒绝打包。
- 容器：列表、详情、创建（支持网络、资源限制、端口、挂载、环境变量、高权限、能力增删与命令覆盖）、启动、停止、重启、删除、日志流、exec 终端、一次性资源统计。
- 镜像：列表、拉取（进度流）、运行（每行「运行」弹窗自动预填镜像默认暴露端口并创建/可选启动容器）、删除、清理（前端提供“清理悬空镜像”与“清理所有未使用镜像”两个入口）。
- 镜像仓库：搜索 Docker Hub 公开仓库（关键词 + 分页）、查看仓库标签（分页）、选择标签复用镜像拉取。
- Compose 项目：创建/保存 compose 文件、列表、up/down/stop/start/restart/build、日志流、删除。
- 网络：列表、创建、删除。
- 系统信息：Docker 版本、API 版本、存储驱动、data-root、镜像源、容器/镜像计数。
- ffos manifest 权限扩展与 systemd `SupplementaryGroups=docker`。
- ffos 管理员 Docker 设置 API：`registry-mirrors`、`proxies`、`data-root`、`live-restore` 的白名单读写与重启。

不负责：多主机/远程 Docker、Swarm/Kubernetes、普通用户只读访问、私有镜像仓库认证、自定义仓库源管理（当前仅支持 Docker Hub 公开 API）、已有容器配置修改/重建（`modify/reset`）、修改 ffos 非特权应用的通用运行模型。

## 接口定义

### 1. ffos manifest 权限（schemaVersion 2）

`manifest.json` 新增可选字段 `permissions`（仅 `schemaVersion: 2` 允许）：

```json
{
  "schemaVersion": 2,
  "id": "com.ffos.docker",
  "name": "Docker 管理",
  "version": "0.1.0",
  "icon": "icon.svg",
  "publisher": "ffos",
  "trust": "trusted",
  "entry": { "type": "iframe", "path": "/" },
  "permissions": ["docker"],
  "service": {
    "command": ["bin/server"],
    "upstream": { "kind": "unix" }
  }
}
```

规则（`internal/apps/manifest.go`、`docs/app-dev/manifest.schema.json`）：

```text
error ValidateManifest(Manifest m)
  参数：m —— 解析后的 manifest
  返回：nil 表示合法；否则返回带 apps.ErrInvalid 哨兵的说明错误
  错误码：无（错误以哨兵包装返回）
```

- `schemaVersion` 允许 `1` 或 `2`；`1` 不允许非空 `permissions`（`permissions: []` 视同未声明，非空则 `ErrInvalid`）。
- `permissions` 允许值集合目前仅 `{"docker"}`；空数组视为未声明；重复项报错；未知权限报错。
- 声明 `permissions` 必须同时声明 `service`（静态应用声明权限报错）。

### 2. ffos systemd 单元生成

```text
string renderUnit(Manifest manifest, installDir, dataPath, configPath, socketPath, portStr, username string) (string, error)
  参数：不变（见 internal/apps/manager.go 现有实现）
  返回：systemd unit 文本
  错误码：ErrNoService（无 service）
```

- 当 `permissions` 含 `docker` 时：`[Unit]` 的 `After=` 追加 `docker.service`；`[Service]` 增加 `SupplementaryGroups=docker`。
- 不含 `docker` 时输出与现状逐字节一致（现有测试保持通过）。

安装前置校验（`internal/apps/manager.go`，在创建目录/用户之前执行）：

```text
func (m *Manager) checkPermissions(manifest Manifest) error
  参数：manifest —— 解析后的 manifest
  返回：nil 表示所需权限可用；否则返回 ErrDockerUnavailable 包装的错误
  错误码：ErrDockerUnavailable（新增哨兵）
```

- 含 `docker` 权限时：要求本机存在 `docker` 组，且 `/var/run/docker.sock` 存在且为 socket；任一不满足则安装失败且不产生任何安装副作用。
- HTTP 层映射：`ErrDockerUnavailable` → `409 APP_DOCKER_UNAVAILABLE`。

### 3. ffos Docker 设置 API（管理员）

路由（`internal/httpapi/server.go`，均管理员）：

```text
GET   /api/v1/docker/settings   → requireAdmin
PATCH /api/v1/docker/settings   → requireAdmin + requireCSRF
```

`GET` 200 响应：

```json
{
  "settings": {
    "registryMirrors": ["https://docker.fnnas.com"],
    "proxies": { "http-proxy": "", "https-proxy": "", "no-proxy": "" },
    "dataRoot": "/vol1/docker",
    "liveRestore": true
  },
  "status": { "active": true }
}
```

`PATCH` 请求体：上述 `settings` 四个键的可选子集（省略表示不修改）：

```json
{ "registryMirrors": ["https://docker.fnnas.com", "https://registry.hub.docker.com"], "liveRestore": true }
```

校验与行为：

- `registryMirrors`：最多 32 项，每项为 `http://` 或 `https://` 且 host 非空、不含空白/控制字符。
- `proxies`：仅允许 `http-proxy`、`https-proxy`、`no-proxy`；前两项为空或 http/https/socks5 URL；`no-proxy` 为空字符串或逗号分隔主机列表字符串，实现仅拒绝空白与控制字符（不逐项解析主机格式）。
- `dataRoot`：非空、绝对路径（以 `/` 开头）、已是规范化路径（`filepath.Clean(raw) == raw`，即拒绝尾部斜杠、冗余斜杠、`.` 段等）、不含 `..` 段与控制字符。
- `liveRestore`：布尔值。
- 写入：读取现有 `/etc/docker/daemon.json`（缺失按 `{}` 视为空配置，GET 返回归一化默认值 `registryMirrors: []`、`proxies` 三键空串、`dataRoot: ""`、`liveRestore: false`，状态码 200），只改白名单对应键（`registry-mirrors`、`proxies`、`data-root`、`live-restore`），保留其它未知键；临时文件 + `fsync` + `chmod 0644` + 原子重命名；原文件存在时写 `.bak` 备份（原文件缺失时不生成 `.bak`）。
- 字段语义：PATCH 中未出现的键保持不变；出现的键整体替换该键——`registryMirrors: []` 删除 `registry-mirrors` 键；`proxies` 整体替换（仅写入非空键，三项皆空则删除 `proxies` 键）；`dataRoot` 必须非空；`liveRestore` 显式写入 `true`/`false`。写入前与现有配置做语义比较（`registryMirrors` 顺序不同视为变化）：无实际变化时不写文件、不重启 `docker`，直接返回 200，且不记录修改审计。
- 错误分界：daemon.json 不可读或不是合法 JSON → `500 DOCKER_SETTINGS_READ_FAILED`（PATCH 不触碰文件）；写入失败 → `500 DOCKER_SETTINGS_APPLY_FAILED`。
- 重启：有实际变化时执行 `systemctl restart docker`；失败时先恢复原文件，随后以同一 runner/context 尽力执行 `systemctl start docker` 恢复服务。`Store.Patch` 返回的 `ErrRestartFailed` 内部错误区分“已恢复旧配置并已启动 docker”与“已恢复旧配置但重新启动 docker 失败（同时含 restart 与 start 错误）”；HTTP 层不向客户端泄露内部错误细节，统一返回 `500 DOCKER_RESTART_FAILED`，消息固定为 `failed to restart docker`。`Store.Patch` 以互斥锁串行化读-改-写、`.bak` 与重启流程，避免并发 PATCH 丢失更新。`status.active` 取 `systemctl is-active docker` 输出等于 `active`；`docker.service` 不存在或查询失败时为 `false`（但该查询失败不使 GET/PATCH 报错）。
- PATCH 成功响应体与 GET 相同（`{settings, status}`，200）。
- 审计：`action="docker.settings.update"`，`target="docker"`，`detail` 只记录被修改的键名列表（不记录代理 URL 中的凭据）。
- 错误码汇总：`400 DOCKER_SETTINGS_INVALID`、`500 DOCKER_SETTINGS_READ_FAILED`、`500 DOCKER_SETTINGS_APPLY_FAILED`、`500 DOCKER_RESTART_FAILED`。
- 依赖注入：新增 `internal/dockerdaemon` 包（daemon.json 路径与 systemctl runner 可注入），`httpapi.Server` 增加可选项 `WithDockerDaemon(...)` 供测试使用。

### 4. 应用后端 HTTP/WS 接口

统一约定：

- 前缀 `/api/`；**所有接口要求管理员**：`X-Ffos-User` 非空且 `X-Ffos-Role == "admin"`，否则 401 `AUTH_REQUIRED` / 403 `FORBIDDEN`（由 ffos 网关注入，不信任客户端自带头）。
- 信任边界：应用只信任 ffos 网关作为客户端；`config.listen()` 在 `net.Listen("unix", ...)` 后立即 `os.Chmod(socketPath, 0o600)`（chmod 失败则关闭 listener 报错），阻止本机其他用户绕过网关直接连接并伪造管理员头；root 网关与同用户本地开发（`ffos-app dev`）仍可连接。
- WebSocket 同源校验：`wsUpgrader.CheckOrigin` 在升级前校验 `Origin`——缺少 Origin 头（CLI/非浏览器客户端/测试）放行；存在时解析出的 Host 必须与请求 `Host` 大小写不敏感一致，否则返回 403，防止跨站 WebSocket 劫持（CSWSH）。
- 请求体上限 1 MiB（Compose 文件同为 1 MiB），JSON 错误信封 `{"error":{"code":"...","message":"..."}}`。
- Docker Engine API 版本通过 `/_ping` 的 `API-Version` 响应头协商（前缀 `/v1.XX`），连接失败返回 503 `DOCKER_UNAVAILABLE`；Docker 404→404 `NOT_FOUND`、400→400 `BAD_REQUEST`、409/304→409 `CONFLICT`、其余→502 `DOCKER_ERROR`。
- 镜像仓库上游（Docker Hub）：默认 `https://hub.docker.com/v2`，可用 `FFOS_DOCKER_HUB_API` 覆盖；图标抓取网页根默认 `https://hub.docker.com`，可用 `FFOS_DOCKER_HUB_WEB` 覆盖；客户端超时 15s、API 响应体上限 4 MiB、网页/图标上限 2 MiB；代理优先 `HTTP(S)_PROXY` 环境变量，未设置时每次请求读取 `/etc/docker/daemon.json` 的 `proxies`（按 `https-proxy`/`http-proxy` 与 `no-proxy` 选择，文件不可读或非法配置静默直连，不泄露代理凭据）。错误映射：上游 404→404 `NOT_FOUND`、429→429 `RATE_LIMITED`、其他非 2xx→502 `REGISTRY_ERROR`；网络/超时/取消→503 `REGISTRY_UNAVAILABLE`；解码失败→502 `REGISTRY_ERROR`。
- 路径参数容器 id/name 需匹配 `^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`；镜像引用匹配 `^[a-zA-Z0-9][a-zA-Z0-9._/:@-]*$`；Compose 项目名匹配 `^[a-z0-9][a-z0-9_-]{0,62}$`。
- 容器创建扩展参数：`privileged`（映射 `HostConfig.Privileged`）；`capAdd`/`capDrop` 分别映射 `HostConfig.CapAdd`/`HostConfig.CapDrop`，每组最多 64 项、每项长度不超过 64 且必须匹配 `^[A-Z][A-Z0-9_]*$`（大写字母开头，仅大写字母/数字/下划线），不满足返回 400 `BAD_REQUEST`。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/system/info` | Docker 版本、API 版本、OS/架构、data-root、存储驱动、镜像源、容器/镜像统计（来自 `/info`） |
| GET | `/api/containers?all=1` | 容器列表（id/name/image/state/status/created/ports/labels/composeProject） |
| POST | `/api/containers` | 创建容器：`{name,image,cmd?,entrypoint?,env?,ports?,volumes?,restartPolicy?,network?,labels?,memory?,nanoCpus?,privileged?,capAdd?,capDrop?}` → `{id}` |
| GET | `/api/containers/{id}` | 容器 inspect 摘要（含 config/env/mounts/network/state） |
| POST | `/api/containers/{id}/{action}` | `action` ∈ `start`/`stop`/`restart`（其余返回 404 `NOT_FOUND`）；`stop`/`restart` 支持 `?t=0..300`；成功返回 204 |
| DELETE | `/api/containers/{id}?force=0` | 删除容器 |
| GET | `/api/containers/{id}/stats` | 一次性资源统计：CPU%、内存用量/上限/%、网络 rx/tx、块 IO、PIDs |
| WS | `/api/containers/{id}/logs?follow=1&tail=200&timestamps=0&stdout=1&stderr=1` | 日志流（GET 升级 WebSocket） |
| POST | `/api/containers/{id}/exec` | 创建 exec：`{cmd:["/bin/sh"],tty:true,env?:[]}` → `{id:"<execID>"}` |
| WS | `/api/exec/{execId}` | 附加 exec 终端（见下节协议） |
| GET | `/api/images` | 镜像列表（id/repoTags/repoDigests/size/created/containers） |
| GET | `/api/images/inspect?id=<镜像id或引用>` | 查询镜像默认运行参数：调用 Docker `GET /images/{ref}/json`，返回 `{id,repoTags,exposedPorts:[{port,protocol}]}`；`exposedPorts` 取 `Config.ExposedPorts`，仅接受形如 `80/tcp` 且端口 1-65535、协议 tcp/udp/sctp 的合法键，按端口数值升序、同端口按协议升序排序，始终为数组；非法/缺失 `id`→400 `BAD_REQUEST`（不调用 Docker），镜像不存在→404 `NOT_FOUND` |
| WS | `/api/images/pull?image=<ref>` | 拉取镜像并推送进度（GET 升级 WebSocket，握手前校验镜像引用） |
| POST | `/api/images/remove` | 删除镜像：`{id:"<镜像id或引用>",force?:false}` |
| POST | `/api/images/prune` | 清理镜像：`{all?:true}` → `{spaceReclaimed:N}` |
| GET | `/api/registry/search?q=&page=&pageSize=` | 搜索 Docker Hub 公开仓库：`q` 可省略或为空（此时上游请求 `query=*`，沿用 Docker Hub 默认推荐排序返回热门列表，与飞牛一致），非空时去空白后 1..128 字符且原始值不含控制字符；`page` 1..1000 缺省 1；`pageSize` 1..50 缺省 20 → `{total,page,pageSize,results:[{name,shortDescription,stars,pulls,official,automated}]}` |
| GET | `/api/registry/tags?repository=&page=&pageSize=` | 列出仓库标签：`repository` 匹配 `^[a-z0-9]([a-z0-9._-]*[a-z0-9])?(/[a-z0-9]([a-z0-9._-]*[a-z0-9])?)?$` 且不含 `..`、长度 ≤255，单段名称按 `library/<name>` 查询；`pageSize` 1..100 缺省 50 → `{total,page,pageSize,results:[{name,size,updatedAt,digest}]}` |
| GET | `/api/registry/logo?repository=` | 返回仓库图标二进制：后端读取 Docker Hub 仓库页（官方 `/_/<name>`、其他 `/r/<ns>/<name>`）中 `rel=preload`、`as=image` 的 `href`，仅允许 `*.cloudfront.net`、`gravatar.com`、`*.githubusercontent.com` 与同网页主机；图片上限 2 MiB，仅接受 png/jpeg/webp/gif/x-icon（拒绝 SVG）；内存缓存 24h（含负缓存，最多 256 条）；响应带 `Content-Type`、`X-Content-Type-Options: nosniff`、`Cache-Control: private, max-age=86400`；无图标或类型非法→404 `NOT_FOUND` |
| GET | `/api/networks` | 网络列表 |
| POST | `/api/networks` | 创建网络：`{name,driver?,subnet?}`（driver 默认 `bridge`） |
| DELETE | `/api/networks/{id}` | 删除网络 |
| GET | `/api/compose` | 项目列表（见下方 managed 规则）：`{name, managed, composeFile, containers[], runningCount}` |
| POST | `/api/compose` | 创建/保存 managed 项目：`{name,composeFile}`（写入 `FFOS_APP_DATA_DIR/compose/<name>/docker-compose.yml`） |
| POST | `/api/compose/{name}/{action}` | 仅 managed 项目；action ∈ `up`/`down`/`stop`/`start`/`restart`/`build`（`up` 固定追加 `-d`，即 `up -d`）；非 managed 返回 `400 COMPOSE_NOT_MANAGED`；命令正常结束（含非零退出码）返回 `200 {exitCode,stdout,stderr}`；单次动作超时 120s，启动失败/超时返回 `502 COMPOSE_FAILED` |
| WS | `/api/compose/{name}/logs?follow=1&tail=200` | Compose 项目日志流（GET 升级 WebSocket；仅 managed 项目，非 managed 返回 400 `COMPOSE_NOT_MANAGED`；合并 stdout/stderr，`stream` 固定 `stdout`） |
| DELETE | `/api/compose/{name}?files=1` | 仅 managed 项目：`down` 正常结束后返回 `200 {exitCode,stdout,stderr}`，`files=1` 时删除项目目录（含 down 非零退出码）；执行失败/超时返回 `502 COMPOSE_FAILED` 且保留目录 |

Compose 项目规则（决策）：

- 列表来源合并两处：`<FFOS_APP_DATA_DIR>/compose/<name>/docker-compose.yml` 存在的目录（`managed: true`，`composeFile` 为相对项目目录的文件名 `docker-compose.yml`，即使尚未 `up` 也列出，`runningCount: 0`）；以及容器标签 `com.docker.compose.project=<name>` 聚合出的项目。
- `managedComposeProject` 以 `os.Lstat` 校验项目目录必须位于 composeRoot 内、为真实目录（拒绝符号链接与普通文件）且 `docker-compose.yml` 为普通文件；扫描（`scanManagedComposeProjects`）复用同一判定，动作/日志/删除与保存路径也拒绝穿过符号链接目录写入。
- 仅由标签发现、无管理文件的项目 `managed: false`、`composeFile: ""`，只展示容器与状态；对其执行动作/日志/删除返回 `400 COMPOSE_NOT_MANAGED`，可调用 `POST /api/compose` 保存同名文件将其变为 managed。

WebSocket 协议：

- **日志**（容器/Compose）：服务端→客户端文本帧 JSON `{type:"log",stream:"stdout"|"stderr",text:"<一行>"}`、`{type:"error",code,message}`、`{type:"end"}` 后正常关闭；客户端可发 `{type:"close"}`。容器日志 Docker 日志流 `Tty=false` 时按 8 字节头（streamType 1/2 + 4 字节大端长度）解复用；`Tty=true` 时全按 stdout。Compose 日志以 `docker compose ... logs --tail N [--follow] --no-color` 运行并合并 stdout/stderr 到同一流，因此 `stream` 固定为 `stdout`。单行超过 64 KiB 截断。Docker `tail` 范围 0–5000（Compose 同用该范围，缺省 200）。
- **镜像拉取**：服务端→客户端 `{type:"progress",status,id?,progress?,current?,total?}`、`{type:"done"}`、`{type:"error",code,message}`；客户端无须发送消息。
- **终端**：客户端→服务端 `{type:"input",data}`、`{type:"resize",cols,rows}`、`{type:"close"}`；服务端→客户端 `{type:"output",stream:"stdout"|"stderr",data}`、`{type:"exit",code?}`、`{type:"error",code,message}`。
- 终端实现：exec 会话在内存表中登记 `execId → {containerID, owner, tty, createdAt}`（TTL 1h，惰性清理：在 `Add`/`Get` 时清理过期条目；WebSocket 结束或客户端断开后立即 `Delete`），WS 只允许发起人附加；通过 Unix socket 向 Docker 发 `POST /exec/{id}/start`（`Connection: Upgrade`、`Upgrade: tcp`）建立原始流；resize 调用 `POST /exec/{id}/resize?h=rows&w=cols`；`tty=false` 时解复用 stream 头。客户端断开时读循环会取消上下文并关闭 exec 流（`sync.Once` 防重复关闭），确保主循环不会阻塞在 `stream.Write` 上。

### 5. 前端与 ffos 平台交互

- 应用自身资源与 API 请求使用相对路径（Vite `base: './'`、Vue Router hash 路由），适配 `/apps/<id>/` 子路径；ffos 平台 API 固定为同源根路径（`/api/v1/auth/me`、`/api/v1/docker/settings`，不属于应用前缀，故使用绝对路径作为明确例外）。
- 镜像仓库页：路由 `/registry`（导航「镜像仓库」），打开即调用 `/api/registry/search` 加载默认热门列表（Docker Hub 默认推荐排序），搜索框可输入关键词过滤（每页 20）；仓库卡片通过 `<img loading="lazy">` 请求 `/api/registry/logo?repository=<仓库>` 展示仓库图标，加载失败时回退首字母占位；点击仓库打开标签弹窗调用 `/api/registry/tags`（每页 50，Escape/遮罩/关闭按钮关闭），选择标签后复用 `/api/images/pull` WebSocket 展示拉取进度并可取消；不调用原生对话框；标签弹窗带 `role="dialog"`/`aria-modal="true"`；通用格式化函数位于 `frontend/src/format.ts`。
- 设置页直接以同源浏览器会话调用 ffos API：先 `GET /api/v1/auth/me` 取 `csrfToken`，写操作带 `X-CSRF-Token`；接口 404/不可用时（如 `ffos-app dev`）设置页降级为只读展示 `/api/system/info`，不阻塞其他页面。
- 主题：监听 Host Bridge `ffos:context`（`v: 1`）的 `theme`；`locale` 当前未使用（仅应用 theme），缺省不依赖宿主也能渲染。
- 本地镜像运行：`/images` 每行（含悬空镜像）提供「运行」按钮，点击打开 `ContainerRunDialog`（`role="dialog"`、`aria-modal="true"`，支持 Escape/遮罩/关闭按钮，打开聚焦容器名输入并默认选中）。打开弹窗即调用 `GET /api/images/inspect?id=<imageId 或镜像引用>` 读取镜像声明的默认暴露端口，成功后将每个端口预填为「本地端口=容器端口」的端口映射动态行（协议沿用端口协议，按端口/协议排序，已存在相同容器端口与协议的行不重复添加），提示“已按镜像默认暴露端口预填端口映射（本地端口默认与容器端口相同，可修改或删除）”；镜像无暴露端口时提示可手动添加；加载失败仅显示错误不阻塞手动配置与提交。弹窗参数参考飞牛核心项：镜像标签（多标签时下拉选择，悬空镜像使用完整 `sha256:` 镜像 ID；容器名默认由镜像末段推导）、重启策略（`no`/`always`/`on-failure`/`unless-stopped`）、网络（默认网络为 `network:""`；下拉仅列出自定义网络，内置 `bridge`/`host`/`none` 不列入，不提供 host/none 模式）、CPU 限制（核，换算 `nanoCpus`）、内存限制（MiB，换算字节）、端口映射（本地端口/容器端口/协议 tcp/udp/sctp 动态行）、存储映射（本地绝对路径/容器绝对路径/读写或只读动态行）、环境变量（变量名/值动态行）、高权限运行（`privileged`）、能力增删（逗号/空格分隔，前端转大写去重并校验）与启动命令（支持引号与反斜杠转义的确定性分词）；「创建后立即启动」默认勾选。表单校验与请求组装集中在 `frontend/src/containerForm.ts`（`buildContainerRunRequest`），空白动态行忽略，错误以中文提示展示；提交先 `POST /api/containers`，若勾选立即启动再 `POST /api/containers/{id}/start`；启动失败时容器已创建，关闭弹窗后在页面展示错误并刷新镜像列表。暂不支持 GPU 设备映射、link 与多网络接入。
- 确认弹窗：ffos 桌面 iframe sandbox 不含 `allow-modals`，原生 `alert/confirm/prompt` 被禁用（`confirm` 恒返回 `false`）。应用提供 `frontend/src/confirm.ts`（`askConfirm`/`resolveConfirm` 单例状态）与 `frontend/src/components/ConfirmDialog.vue`（挂载于 `App.vue`），组件带 `role="dialog"`、`aria-modal="true"`，支持 ESC/取消按钮/遮罩点击关闭、打开时聚焦确认按钮、防重复结算；容器/镜像/Compose/网络删除与清理、设置保存均改用应用内确认框。镜像页将清理拆分为「清理悬空镜像」（`POST /api/images/prune` `{all:false}`）与「清理所有未使用镜像」（`{all:true}`，会包含有标签但无容器引用的镜像），两者分别弹出对应风险提示并互斥禁用。

## 数据结构

- `apps.Manifest`（ffos 主仓，JSON 持久化到 DB）：新增 `Permissions []string json:"permissions,omitempty"`；仅 v2 可出现。
- `dockerdaemon.Settings`（非持久化，读写 `/etc/docker/daemon.json`）：`RegistryMirrors []string json:"registryMirrors"`、`Proxies Proxies json:"proxies"`（结构体字段 `HTTPProxy`/`HTTPSProxy`/`NoProxy`，JSON `http-proxy`/`https-proxy`/`no-proxy`）、`DataRoot string json:"dataRoot"`、`LiveRestore bool json:"liveRestore"`；对应 daemon.json 内部键为 `registry-mirrors`、`proxies`、`data-root`、`live-restore`。
- `dockerdaemon.fileState`（包内未导出）：`entries map[string]json.RawMessage`（保留未知键，不丢用户手写配置）、`content []byte`（原文件字节，用于 `.bak`/回滚）、`existed bool`。
- 应用后端 `DockerClient`：`{socketPath, baseURL, hc, streamHC, mu, apiVersion}`；`apiVersion` 在首次请求时经 `/_ping` 惰性协商并加锁缓存（非启动时获取）。
- `ExecSession`（内存，TTL 1h）：`{execID, containerID, ownerUsername, tty, createdAt}`。
- `ComposeProject`：`{name, managed, composeFile, containers:[ComposeContainer{id,name,state,status,service}], runningCount}`。
- 镜像运行默认端口：`ImageExposedPort`（`port`、`protocol`）、`ImageInspect`（`id`、`repoTags`、`exposedPorts`）；前端 `defaultPortRows` 将默认端口转为 `{hostPort:String(port),containerPort:String(port),protocol}` 行并过滤非法端口。
- 镜像仓库查询：`RegistryRepo`（`name/shortDescription/stars/pulls/official/automated`）、`RegistrySearchResult`（`total/page/pageSize/results`）、`RegistryTag`（`name/size/updatedAt/digest`）、`RegistryTagsResult`（`total/page/pageSize/results`）、`RegistryLogo`（`Data []byte`、`ContentType string`）；`HubRegistryClient` 持有 `baseURL`、`webBaseURL`、带超时/代理的 `*http.Client` 与图标内存缓存 `logoCache`（条目含 `logo/notFound/expires`）。

## 流程

1. **安装带 docker 权限的应用**：上传 `.opkg` → 验签 → 解析 manifest（v2，`permissions:["docker"]`）→ `checkPermissions` 校验 `docker` 组与 `/var/run/docker.sock` → 建目录/专用用户 → `renderUnit` 写 `SupplementaryGroups=docker` 且 `After=... docker.service` → 启动服务。
2. **容器列表/操作**：浏览器 → ffos 网关（会话校验 + 注入 `X-Ffos-*`，剥离伪造头/Cookie）→ 应用后端 `requireAdmin` → Docker Engine API（Unix socket）→ JSON 返回。
3. **容器日志**：浏览器 WebSocket → 网关（WebSocket 透传）→ 应用后端校验管理员 → Docker `/containers/{id}/logs?follow=...` → 解复用后逐行推 JSON。
4. **容器终端**：`POST /api/containers/{id}/exec` 创建并登记 exec 会话 → 浏览器连 `WS /api/exec/{execId}` → 后端以 `Upgrade: tcp` 附加 Docker exec 流 → 双向转发 input/output/resize；流结束发 `exit`。
5. **镜像拉取**：`WS /api/images/pull?image=...` → Docker `/images/create?fromImage=...&tag=...` → 将进度 JSON 归一化推送，完成后发 `done`。
6. **Compose**：`POST /api/compose` 校验名称并写文件（`0700` 目录、`0600` 文件）→ 动作接口以固定 argv 执行 `docker compose -p <name> -f <file> <fixed action>`（`up` 追加 `-d`，即 `up -d`；`SysProcAttr{Setpgid:true}`，超时 120s 杀进程组）→ 返回退出码/输出（非零退出码仍 200）；删除先固定 argv `down`，正常结束后 `files=1` 删除目录；日志流以合并 stdout/stderr 的 `logs --tail N [--follow] --no-color` 运行并逐行推送（`stream` 固定 `stdout`）；`docker compose` 缺失（启动探测失败）时返回 503 `COMPOSE_UNAVAILABLE`。
7. **Daemon 设置**：设置页 `GET /api/v1/docker/settings`（管理员）→ 返回白名单字段与 `status.active`；`PATCH`（管理员 + CSRF）→ 校验字段 → 读 daemon.json（保留未知键）→ 原子写 + `.bak` → `systemctl restart docker` → 成功回 200 并写审计；重启失败恢复旧文件并尽力 `systemctl start docker` 恢复服务，HTTP 统一回 500 `DOCKER_RESTART_FAILED`（消息 `failed to restart docker`，恢复细节保留在 `Store.Patch` 内部错误中）。
8. **镜像仓库**：镜像仓库页打开加载默认热门列表 → `GET /api/registry/search`（未传 `q` 时后端以 `query=*` 请求 Docker Hub，沿用默认推荐排序）→ 校验管理员/参数 → 归一化结果分页返回；输入关键词后按 `query=<关键词>` 搜索；列表项图标通过 `GET /api/registry/logo` 由后端抓取 Docker Hub 仓库页预加载图标并缓存后返回；选择仓库 → `GET /api/registry/tags` → 请求 `/v2/repositories/<library/或 namespace>/<name>/tags` → 返回标签列表；选择标签 → 复用 `WS /api/images/pull?image=<repo>:<tag>` 拉取并展示进度，完成后可跳转本地镜像页。
9. **本地镜像运行**：本地镜像页点击「运行」→ 弹窗并发加载网络列表与 `GET /api/images/inspect?id=<imageId>` → 将 `exposedPorts` 预填为端口映射行（默认本地端口=容器端口，可改可删）→ 用户提交后 `POST /api/containers` 创建 → 勾选「创建后立即启动」时再 `POST /api/containers/{id}/start`。

## 依赖

- 应用后端：Go 1.22+ 标准库 + `github.com/gorilla/websocket`（同 `apps/ssh-terminal` 先例）；不引入 Docker SDK，直接以 `net/http` 访问 Unix socket。Docker Engine ≥ 20.10（API ≥ 1.41）；运行用户需在 `docker` 组。
- Compose 功能依赖宿主机 `docker compose` v2 插件；缺失时仅该功能返回 503，其余功能不受影响。
- 前端构建：Node ≥ 18、Vue 3、Vue Router 4、Vite、TypeScript、`@xterm/xterm` + `@xterm/addon-fit`；所有资源本地打包，不使用 CDN。
- 镜像仓库：运行时需能通过 HTTPS 访问 Docker Hub API（或 `FFOS_DOCKER_HUB_API` 指定的兼容镜像服务）；无直连网络时配置 `HTTP(S)_PROXY` 或通过 ffos 设置写入 `/etc/docker/daemon.json` 的 `proxies`（应用自动复用）。仅公开仓库，不支持私有认证。
- ffos 主仓：不新增第三方依赖；root 进程调用 `systemctl`，读写 `/etc/docker/daemon.json`。
- 应用包不携带平台私钥；本地/集成测试用临时生成的测试密钥对签发 `app-key.json`，正式打包前由平台方用离线平台私钥为 `com.ffos.docker` / `Docker 管理` 签发后放到工程根。

## 测试要点

- ffos manifest：v1/v2 正常解析、v1 带权限拒绝、v2 权限白名单/重复/静态应用拒绝、未知权限拒绝。
- ffos 安装/单元：含 docker 权限 unit 含 `SupplementaryGroups=docker`；无权限输出不变；缺 docker 组或 socket 时安装失败且无副作用。
- ffos 设置 API：管理员与普通用户、CSRF、字段校验边界、未知键保留、原子写、重启失败回滚+恢复启动（成功/失败分支）、并发 Patch 串行化、审计记录、不可读 daemon.json。
- 应用后端：管理员鉴权（401/403）、路径/名称校验、Docker 错误映射；基于假 Docker API（httptest，Unix 或 TCP）覆盖容器/镜像/网络/Compose 接口；WebSocket 日志/终端/拉取协议（gorilla 客户端测试）、同源 Origin 校验；exec 会话归属与 TTL、客户端断开解除流写入阻塞；Unix socket `0600` 权限；Compose 符号链接项目目录拒绝。
- Compose：名称校验、文件写入位置与权限、固定 argv 构造（注入 runner）、CLI 缺失返回 503。
- 前端：`npm run type-check` 与 `npm run build` 通过；确认弹窗逻辑 Node 测试（`frontend/scripts/confirm-test.mjs`）、容器运行表单逻辑 Node 测试（`frontend/scripts/container-form-test.mjs`）与 iframe sandbox 浏览器验证；页面在 `/apps/<id>/` 子路径与无宿主上下文下均可渲染。
- 镜像仓库：搜索/标签参数校验与分页边界、空关键词默认热门列表（`query=*`，Docker Hub 默认推荐排序）、管理员鉴权、上游路径/查询参数构造（官方仓库补 `library/` 前缀）、字段归一化与时间解析、上游 404/429/5xx、非 JSON 响应与网络错误映射、daemon.json 代理读取/no-proxy/无效配置回退；仓库图标端点与客户端：页面预加载提取、域名白名单、SVG/非图片拒绝、大小限制、成功/负缓存与 404/网络/上游错误映射、前端图标失败回退；前端页面构建与类型检查。
- 容器创建/运行参数：`TestCreateContainerValidationAndMapping` 覆盖 `privileged`/`capAdd`/`capDrop` 映射、能力名称大写/超长/非法字符校验；`buildContainerRunRequest` 覆盖完整/最小输入、空白行忽略、命令引号/转义分词、能力归一化去重及各字段中文校验错误；本机浏览器在 `ffos-app dev` 网关下通过镜像页「运行」弹窗自动预填 `nginx:alpine` 默认 `80/tcp` 端口行，修改本地端口为随机空闲端口后创建并启动，Docker inspect 验证高权限、能力、环境变量与端口映射；镜像 inspect 端点 `TestInspectImageDefaults` 覆盖默认端口排序/过滤非法键/取空数组/非法参数/管理员鉴权，`defaultPortRows` 覆盖默认端口到动态行转换。
- 集成冒烟（本机 Docker）：`ffos-app dev` 下完成容器列表/启动停止/日志/终端、镜像拉取/运行/删除、网络创建删除、Compose up/down。

## TASK-002：容器页快捷操作设计（已实施）

本需求不新增后端接口，复用现有 `GET /api/containers`、详情页 exec/日志 WS 能力，主要改动集中在前端容器列表与详情路由联动；详细需求见 `需求分析/REQ-002-container-actions.md`。实现已落地：`frontend/src/containerActions.ts` 负责端口过滤、URL 构造、Host Bridge/独立页打开与 panel 白名单；`ContainersView.vue` 提供单端口「打开链接」按钮与多端口原生下拉、`Shell` 与 `日志` 入口；`ContainerDetailView.vue` 按 `?panel=terminal|logs` 自动启动现有终端/日志。

### 职责与边界（TASK-002）

- 容器列表（`frontend/src/views/ContainersView.vue`）新增三个快捷入口：
  - 「打开链接」：仅运行中且存在有效 TCP 公开端口映射（`type==='tcp'`、`publicPort` 为 1-65535 整数）时显示；单端口直接打开，多端口使用原生下拉选择（展示 `publicPort → privatePort/tcp`）。
  - 「Shell」：仅运行中显示；导航到 `/containers/<id>?panel=terminal`。
  - 「日志」：任何状态显示；导航到 `/containers/<id>?panel=logs`。
- 容器详情（`frontend/src/views/ContainerDetailView.vue`）读取白名单 query `panel`：`terminal` 时在详情加载后且容器运行中自动调用 `openTerminal()`；`logs` 时自动调用 `startLogs()`；未知值忽略。保留原有手动「打开终端」「开始日志」按钮与连接关闭/重连行为。
- 新增纯逻辑模块 `frontend/src/containerActions.ts`：
  - `listQuickAccessPorts(container)`：只保留运行中且 `publicPort` 为有效整数的 TCP 端口映射，返回稳定顺序的 `{publicPort, privatePort, protocol}`；非运行容器/无端口/非法端口返回空数组。
  - `buildAccessURL(scheme, hostname, publicPort)`：仅接受 `http:`/`https:`、非空 hostname 与 1-65535 端口，生成 `scheme//hostname:port`（IPv6 hostname 由浏览器 `location.hostname` 原样带入），非法输入抛错，不做任意来源 URL。
  - `panelFromQuery(value)`：只返回 `terminal`/`logs` 或其他 `''`。
  - `openInHostOrTab(url)`：非 http/https 拒绝；在 iframe 中通过 `window.parent.postMessage({type:'ffos:open',v:1,appId:'com.ffos.docker',url}, '*')` 请求宿主打开（ffos `handleAppMessage` 会再次校验 `http(s)` 并 `window.open('_blank','noopener,noreferrer')`）；独立页面（`window.parent===window`）回退 `window.open(url,'_blank','noopener,noreferrer')`。
- 不负责：复制/导出/重置/升级容器、后端 API、Docker 网络/端口探测；不读取容器 `ports[].ip` 构造 URL，也不支持 fnOS 的 `fnDomain` 映射。

### 流程与安全要点（TASK-002）

1. 列表加载 → 计算每行快捷访问端口；用户点击「打开链接」→ 单端口或多端口菜单选择 → 由当前页面协议/hostname + 公开端口构造目标 URL → Host Bridge `ffos:open` 或独立页 `window.open`。
2. 点击 Shell/日志 → 跳转详情并携带 `panel` query；详情 `onMounted`/路由挂载先加载详情，再按白名单 query 自动执行对应启动动作，且通过 `disposed`/已启动状态防止卸载后启动或重复启动。
3. sandbox `allow-popups` 缺失，禁止依赖 iframe 内 `window.open` 作为宿主环境主路径；`ffos:open` 之外不发送任何宿主消息；URL 仅由受校验的当前页面协议/hostname 与数字端口组成，拒绝 `javascript:` 等协议与越界端口。
4. 错误与资源清理沿用详情页既有实现：自动启动的日志/终端 WebSocket 在离开页面时关闭、xterm 释放、定时器清理，不新增后端资源。

### 测试要点（TASK-002）

- `frontend/scripts/container-actions-test.mjs`：运行中/非运行容器过滤、无端口、非法 `publicPort`、多端口列表、IPv6 hostname、非法 URL scheme/端口拒绝、`panelFromQuery` 白名单、Host Bridge 消息载荷（`v:1`/`type:ffos:open`/`appId`/`url`）与独立页回退分支。
- 浏览器冒烟：`ffos-app dev` 下验证列表快捷入口与多端口菜单；通过 sandbox iframe（含模拟宿主监听 `ffos:open`）验证不会调用被阻止的弹窗且消息 URL 正确；点击 Shell/日志验证详情自动打开终端/自动开始日志，已停止容器不显示 Shell；现有启停重启删除与详情按钮回归。
- 后端无需新增接口，现有 `make test` 保持通过；前端 `vue-tsc --noEmit`、`make web-build`、`make pack` 通过。

## 修改日志

| 日期 | 版本 | 说明 |
| --- | --- | --- |
| 2026-12-23 | 0.1.0 | 初稿：REQ-001 / TASK-001 详细设计 |
| 2026-12-23 | 0.1.0 | 同步实现细节：容器动作合并路由、镜像拉取 GET/WS、Compose 日志合并输出与退出语义、打包排除项与产物说明 |
| 2026-12-23 | 0.1.0 | 最终整分支审查修复：补充 socket 0600 信任边界、WS 同源 Origin 校验、exec 惰性清理与断开关闭流、Compose 符号链接目录拒绝、daemon 重启失败回滚恢复、应用内确认弹窗、locale 未使用说明与 `.claude` 打包排除 |
| 2026-12-23 | 0.1.0 | 文档审核修订：对齐数据结构真实类型/字段与懒加载时机、v1 空 permissions 语义、校验规则边界、`.bak`/语义比较条件、Compose `up -d`、HTTP 通用重启错误信息、平台 API 绝对路径例外与方法签名 |
| 2026-12-23 | 0.1.0 | 镜像页清理操作拆分为「清理悬空镜像」与「清理所有未使用镜像」两个入口，明确 `all:false`/`all:true` 语义与风险提示 |
| 2026-12-23 | 0.1.0 | 新增镜像仓库功能：Docker Hub 公开仓库搜索与标签接口、前端 `/registry` 页面与标签弹窗、代理回退策略、错误映射与测试要点；无关键词时默认加载 Docker Hub 推荐排序的热门列表 |
| 2026-12-23 | 0.1.0 | 镜像仓库图标改为后端从 Docker Hub 仓库页获取并缓存（`/api/registry/logo`），前端展示真实仓库图标并在失败时回退首字母 |
| 2026-12-25 | 0.1.0 | 打包脚本收紧为运行时白名单：只打入 `manifest.json`、`icon.svg`、`bin/server`、`ui/` 与存在时的 `app-key.json`，不再把源码/文档/工具/本机凭据带入 `.opkg` |
| 2026-12-23 | 0.1.0 | 本地镜像页新增「运行」与 `ContainerRunDialog`（飞牛核心参数），后端创建接口新增 `privileged`/`capAdd`/`capDrop` 校验与映射，前端新增 `containerForm.ts` 表单逻辑测试 |
| 2026-12-23 | 0.1.0 | 新增 `GET /api/images/inspect` 返回镜像默认暴露端口；运行弹窗打开时自动预填端口映射行（本地端口默认等于容器端口，可改可删），补充 `defaultPortRows` 与接口测试记录 |
| 2026-12-23 | 0.1.0 | 修正镜像仓库空关键词排序：移除 `ordering=-pull_count`，沿用 Docker Hub 默认推荐排序，避免刷下载量镜像占据前列；同步 UI 文案与测试 |
| 2026-12-23 | 0.1.0 | 登记 TASK-002（native）：设计容器列表快捷访问/打开链接（Host Bridge `ffos:open`）、Shell、日志入口与详情 `panel` 自动启动流程（待实施） |
| 2026-12-23 | 0.1.0 | 完成 TASK-002 实现：`containerActions.ts` + 列表快捷访问/Shell/日志入口 + 详情 `panel` 自动启动；新增逻辑测试与 sandbox iframe 浏览器冒烟记录 |
