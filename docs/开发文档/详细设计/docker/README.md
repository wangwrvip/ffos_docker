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
- 打包：`make pack` 依赖前端构建产物 `ui/` 与 Go 后端 `bin/server`，生成 `dist/com.ffos.docker.opkg`；包根包含 `manifest.json`、`icon.svg`、`bin/server`、`ui/index.html`、`ui/assets/*` 等，排除 `.git`、`node_modules`、`frontend/node_modules`、`dist`、`.ffos-dev`、`*.opkg`、`fnos.host`、`.claude`、`.doc-kit`、`.superpowers`。
- 容器：列表、详情、创建、启动、停止、重启、删除、日志流、exec 终端、一次性资源统计。
- 镜像：列表、拉取（进度流）、删除、清理。
- Compose 项目：创建/保存 compose 文件、列表、up/down/stop/start/restart/build、日志流、删除。
- 网络：列表、创建、删除。
- 系统信息：Docker 版本、API 版本、存储驱动、data-root、镜像源、容器/镜像计数。
- ffos manifest 权限扩展与 systemd `SupplementaryGroups=docker`。
- ffos 管理员 Docker 设置 API：`registry-mirrors`、`proxies`、`data-root`、`live-restore` 的白名单读写与重启。

不负责：多主机/远程 Docker、Swarm/Kubernetes、普通用户只读访问、公网 Hub 镜像搜索、已有容器配置修改/重建（`modify/reset`）、修改 ffos 非特权应用的通用运行模型。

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
- 路径参数容器 id/name 需匹配 `^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`；镜像引用匹配 `^[a-zA-Z0-9][a-zA-Z0-9._/:@-]*$`；Compose 项目名匹配 `^[a-z0-9][a-z0-9_-]{0,62}$`。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/system/info` | Docker 版本、API 版本、OS/架构、data-root、存储驱动、镜像源、容器/镜像统计（来自 `/info`） |
| GET | `/api/containers?all=1` | 容器列表（id/name/image/state/status/created/ports/labels/composeProject） |
| POST | `/api/containers` | 创建容器：`{name,image,cmd?,entrypoint?,env?,ports?,volumes?,restartPolicy?,network?,labels?,memory?,nanoCpus?}` → `{id}` |
| GET | `/api/containers/{id}` | 容器 inspect 摘要（含 config/env/mounts/network/state） |
| POST | `/api/containers/{id}/{action}` | `action` ∈ `start`/`stop`/`restart`（其余返回 404 `NOT_FOUND`）；`stop`/`restart` 支持 `?t=0..300`；成功返回 204 |
| DELETE | `/api/containers/{id}?force=0` | 删除容器 |
| GET | `/api/containers/{id}/stats` | 一次性资源统计：CPU%、内存用量/上限/%、网络 rx/tx、块 IO、PIDs |
| WS | `/api/containers/{id}/logs?follow=1&tail=200&timestamps=0&stdout=1&stderr=1` | 日志流（GET 升级 WebSocket） |
| POST | `/api/containers/{id}/exec` | 创建 exec：`{cmd:["/bin/sh"],tty:true,env?:[]}` → `{id:"<execID>"}` |
| WS | `/api/exec/{execId}` | 附加 exec 终端（见下节协议） |
| GET | `/api/images` | 镜像列表（id/repoTags/repoDigests/size/created/containers） |
| WS | `/api/images/pull?image=<ref>` | 拉取镜像并推送进度（GET 升级 WebSocket，握手前校验镜像引用） |
| POST | `/api/images/remove` | 删除镜像：`{id:"<镜像id或引用>",force?:false}` |
| POST | `/api/images/prune` | 清理镜像：`{all?:true}` → `{spaceReclaimed:N}` |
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
- 设置页直接以同源浏览器会话调用 ffos API：先 `GET /api/v1/auth/me` 取 `csrfToken`，写操作带 `X-CSRF-Token`；接口 404/不可用时（如 `ffos-app dev`）设置页降级为只读展示 `/api/system/info`，不阻塞其他页面。
- 主题：监听 Host Bridge `ffos:context`（`v: 1`）的 `theme`；`locale` 当前未使用（仅应用 theme），缺省不依赖宿主也能渲染。
- 确认弹窗：ffos 桌面 iframe sandbox 不含 `allow-modals`，原生 `alert/confirm/prompt` 被禁用（`confirm` 恒返回 `false`）。应用提供 `frontend/src/confirm.ts`（`askConfirm`/`resolveConfirm` 单例状态）与 `frontend/src/components/ConfirmDialog.vue`（挂载于 `App.vue`），组件带 `role="dialog"`、`aria-modal="true"`，支持 ESC/取消按钮/遮罩点击关闭、打开时聚焦确认按钮、防重复结算；容器/镜像/Compose/网络删除与清理、设置保存均改用应用内确认框。

## 数据结构

- `apps.Manifest`（ffos 主仓，JSON 持久化到 DB）：新增 `Permissions []string json:"permissions,omitempty"`；仅 v2 可出现。
- `dockerdaemon.Settings`（非持久化，读写 `/etc/docker/daemon.json`）：`RegistryMirrors []string json:"registryMirrors"`、`Proxies Proxies json:"proxies"`（结构体字段 `HTTPProxy`/`HTTPSProxy`/`NoProxy`，JSON `http-proxy`/`https-proxy`/`no-proxy`）、`DataRoot string json:"dataRoot"`、`LiveRestore bool json:"liveRestore"`；对应 daemon.json 内部键为 `registry-mirrors`、`proxies`、`data-root`、`live-restore`。
- `dockerdaemon.fileState`（包内未导出）：`entries map[string]json.RawMessage`（保留未知键，不丢用户手写配置）、`content []byte`（原文件字节，用于 `.bak`/回滚）、`existed bool`。
- 应用后端 `DockerClient`：`{socketPath, baseURL, hc, streamHC, mu, apiVersion}`；`apiVersion` 在首次请求时经 `/_ping` 惰性协商并加锁缓存（非启动时获取）。
- `ExecSession`（内存，TTL 1h）：`{execID, containerID, ownerUsername, tty, createdAt}`。
- `ComposeProject`：`{name, managed, composeFile, containers:[ComposeContainer{id,name,state,status,service}], runningCount}`。

## 流程

1. **安装带 docker 权限的应用**：上传 `.opkg` → 验签 → 解析 manifest（v2，`permissions:["docker"]`）→ `checkPermissions` 校验 `docker` 组与 `/var/run/docker.sock` → 建目录/专用用户 → `renderUnit` 写 `SupplementaryGroups=docker` 且 `After=... docker.service` → 启动服务。
2. **容器列表/操作**：浏览器 → ffos 网关（会话校验 + 注入 `X-Ffos-*`，剥离伪造头/Cookie）→ 应用后端 `requireAdmin` → Docker Engine API（Unix socket）→ JSON 返回。
3. **容器日志**：浏览器 WebSocket → 网关（WebSocket 透传）→ 应用后端校验管理员 → Docker `/containers/{id}/logs?follow=...` → 解复用后逐行推 JSON。
4. **容器终端**：`POST /api/containers/{id}/exec` 创建并登记 exec 会话 → 浏览器连 `WS /api/exec/{execId}` → 后端以 `Upgrade: tcp` 附加 Docker exec 流 → 双向转发 input/output/resize；流结束发 `exit`。
5. **镜像拉取**：`WS /api/images/pull?image=...` → Docker `/images/create?fromImage=...&tag=...` → 将进度 JSON 归一化推送，完成后发 `done`。
6. **Compose**：`POST /api/compose` 校验名称并写文件（`0700` 目录、`0600` 文件）→ 动作接口以固定 argv 执行 `docker compose -p <name> -f <file> <fixed action>`（`up` 追加 `-d`，即 `up -d`；`SysProcAttr{Setpgid:true}`，超时 120s 杀进程组）→ 返回退出码/输出（非零退出码仍 200）；删除先固定 argv `down`，正常结束后 `files=1` 删除目录；日志流以合并 stdout/stderr 的 `logs --tail N [--follow] --no-color` 运行并逐行推送（`stream` 固定 `stdout`）；`docker compose` 缺失（启动探测失败）时返回 503 `COMPOSE_UNAVAILABLE`。
7. **Daemon 设置**：设置页 `GET /api/v1/docker/settings`（管理员）→ 返回白名单字段与 `status.active`；`PATCH`（管理员 + CSRF）→ 校验字段 → 读 daemon.json（保留未知键）→ 原子写 + `.bak` → `systemctl restart docker` → 成功回 200 并写审计；重启失败恢复旧文件并尽力 `systemctl start docker` 恢复服务，HTTP 统一回 500 `DOCKER_RESTART_FAILED`（消息 `failed to restart docker`，恢复细节保留在 `Store.Patch` 内部错误中）。

## 依赖

- 应用后端：Go 1.22+ 标准库 + `github.com/gorilla/websocket`（同 `apps/ssh-terminal` 先例）；不引入 Docker SDK，直接以 `net/http` 访问 Unix socket。Docker Engine ≥ 20.10（API ≥ 1.41）；运行用户需在 `docker` 组。
- Compose 功能依赖宿主机 `docker compose` v2 插件；缺失时仅该功能返回 503，其余功能不受影响。
- 前端构建：Node ≥ 18、Vue 3、Vue Router 4、Vite、TypeScript、`@xterm/xterm` + `@xterm/addon-fit`；所有资源本地打包，不使用 CDN。
- ffos 主仓：不新增第三方依赖；root 进程调用 `systemctl`，读写 `/etc/docker/daemon.json`。
- 应用包不携带平台私钥；本地/集成测试用临时生成的测试密钥对签发 `app-key.json`，正式打包前由平台方用离线平台私钥为 `com.ffos.docker` / `Docker 管理` 签发后放到工程根。

## 测试要点

- ffos manifest：v1/v2 正常解析、v1 带权限拒绝、v2 权限白名单/重复/静态应用拒绝、未知权限拒绝。
- ffos 安装/单元：含 docker 权限 unit 含 `SupplementaryGroups=docker`；无权限输出不变；缺 docker 组或 socket 时安装失败且无副作用。
- ffos 设置 API：管理员与普通用户、CSRF、字段校验边界、未知键保留、原子写、重启失败回滚+恢复启动（成功/失败分支）、并发 Patch 串行化、审计记录、不可读 daemon.json。
- 应用后端：管理员鉴权（401/403）、路径/名称校验、Docker 错误映射；基于假 Docker API（httptest，Unix 或 TCP）覆盖容器/镜像/网络/Compose 接口；WebSocket 日志/终端/拉取协议（gorilla 客户端测试）、同源 Origin 校验；exec 会话归属与 TTL、客户端断开解除流写入阻塞；Unix socket `0600` 权限；Compose 符号链接项目目录拒绝。
- Compose：名称校验、文件写入位置与权限、固定 argv 构造（注入 runner）、CLI 缺失返回 503。
- 前端：`npm run type-check` 与 `npm run build` 通过；确认弹窗逻辑 Node 测试（`frontend/scripts/confirm-test.mjs`）与 iframe sandbox 浏览器验证；页面在 `/apps/<id>/` 子路径与无宿主上下文下均可渲染。
- 集成冒烟（本机 Docker）：`ffos-app dev` 下完成容器列表/启动停止/日志/终端、镜像拉取删除、网络创建删除、Compose up/down。

## 修改日志

| 日期 | 版本 | 说明 |
| --- | --- | --- |
| 2026-12-23 | 0.1.0 | 初稿：REQ-001 / TASK-001 详细设计 |
| 2026-12-23 | 0.1.0 | 同步实现细节：容器动作合并路由、镜像拉取 GET/WS、Compose 日志合并输出与退出语义、打包排除项与产物说明 |
| 2026-12-23 | 0.1.0 | 最终整分支审查修复：补充 socket 0600 信任边界、WS 同源 Origin 校验、exec 惰性清理与断开关闭流、Compose 符号链接目录拒绝、daemon 重启失败回滚恢复、应用内确认弹窗、locale 未使用说明与 `.claude` 打包排除 |
| 2026-12-23 | 0.1.0 | 文档审核修订：对齐数据结构真实类型/字段与懒加载时机、v1 空 permissions 语义、校验规则边界、`.bak`/语义比较条件、Compose `up -d`、HTTP 通用重启错误信息、平台 API 绝对路径例外与方法签名 |
