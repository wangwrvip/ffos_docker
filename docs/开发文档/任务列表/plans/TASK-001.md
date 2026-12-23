# ffos Docker 管理应用 Implementation Plan

> **状态说明（2026-12-23）**：本文件是历史实施计划，TASK-001 全部任务已完成。最终实现与约束以 `docs/开发文档/详细设计/docker/README.md` 及代码为准；计划中若干早期描述已被后续设计/实现取代，例如 WebSocket `CheckOrigin` 已改为同源 Host 校验（而非恒 true）、Compose `up` 固定附加 `-d`、网络创建使用 `POST /networks/create`、`make web-test` 含确认弹窗逻辑测试且构建由 `make web-build` 负责、socket 权限为 0600。步骤复选框保持计划原文，不代表未完成。

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 为 ffos 交付独立 Docker 管理应用 `com.ffos.docker`（容器/镜像/Compose/网络/设置），并在 ffos 主仓补齐 `docker` 权限声明与管理员 daemon 设置 API。

**Architecture:** 两仓协作。`ffos_docker` 是独立 Go 服务应用（Vue 3 SPA + Go 后端，经 `/apps/<id>/` 网关，应用用户属于 `docker` 组，直接调 Docker Engine API 与 `docker compose` CLI）；`ffos` 主仓负责 manifest v2 `permissions` 校验、systemd 单元 `SupplementaryGroups=docker`、以及 root 进程执行的管理员 `GET/PATCH /api/v1/docker/settings`。所有应用接口要求管理员（`X-Ffos-Role=admin`）。

**Tech Stack:** Go 1.22+（后端 `gorilla/websocket` v1.5.3，无 Docker SDK）、Vue 3 + TypeScript + Vite + Vue Router + xterm.js、Docker Engine API over Unix socket、`docker compose` v2 CLI、ffos 现有 Go/SQLite/systemd 基础设施。

**Spec:** `docs/开发文档/详细设计/docker/README.md`（与 `docs/开发文档/需求分析/REQ-001-ffos-docker-manager.md`、`docs/开发文档/概要设计.md` 一起读）

## Global Constraints

- 两仓路径约定：本仓根 = `ffos_docker/`；ffos 主仓根 = `../ffos/`（如 `/home/wangwenrong/work/wangwrtest/ffos`）。改动分别落在两仓，最终都需验证。
- 应用标识：`id=com.ffos.docker`、`name=Docker 管理`、`version=0.1.0`、`publisher=ffos`、`trust=trusted`、`entry={type:iframe,path:"/"}`、`schemaVersion=2`、`permissions=["docker"]`、`service.command=["bin/server"]`、`service.upstream.kind="unix"`。
- 后端依赖只允许 `github.com/gorilla/websocket v1.5.3`（不引入 Docker SDK）；ffos 主仓不新增第三方依赖。
- 所有应用后端接口要求 `X-Ffos-User` 非空且 `X-Ffos-Role == "admin"`；缺失/非管理员返回 401/403；不信任客户端自传的 `X-Ffos-*`（由 ffos 网关清洗注入）。ffos 设置 API 使用 `requireAdmin` + `requireCSRF`。
- 前端资源与 API 全部使用相对路径，支持挂在 `/apps/<id>/` 子路径；不引用 CDN；Vite `base: './'`；UI 路由使用 hash 模式。
- 请求体上限 1 MiB；Docker 错误统一映射：连接失败 → `503 DOCKER_UNAVAILABLE`，404 → `404 NOT_FOUND`，400 → `400 BAD_REQUEST`，409/304 → `409 CONFLICT`，其余 → `502 DOCKER_ERROR`；错误响应体为 `{"error":{"code":"...","message":"..."}}`。
- daemon.json 白名单键：`registry-mirrors`、`proxies`、`data-root`、`live-restore`；其它键必须保留；写文件原子替换 + `.bak` 备份。
- 项目约定：git 提交必须得到用户明确允许/主动退出；未获允许时跳过每个任务末尾的 Commit 步骤并保留工作区改动。每次阶段完成后按 AGENTS.md 同步 `docs/开发文档/记忆/进度记忆.md`；文档变更后运行 `python3 tools/doc_kit/doc_lint.py`。
- 注释：函数/类型/常量/关键语句使用中文注释（模板见 `AGENTS.md` 项目约定）；Go 代码用 `gofmt` 格式化。

## Review Focus

- **伪造身份/越权直连**：未带 `X-Ffos-User`、普通用户或伪造 `X-Ffos-Role` 直接访问应用 socket/WS 时，期望一律 401/403，不泄露 Docker 数据；由 Task 5 的鉴权测试与各 WS 任务覆盖。
- **Docker daemon 不可用或中途断开**：期望所有接口稳定返回 503/错误消息且无 panic、无 goroutine/WS 悬挂；由 Task 5 `dockerError` 测试与 Task 7/8/9 WS 断流测试覆盖。
- **名称/路径/大小边界**：容器名、Compose 项目名含 `..`/`/`、非法镜像引用、超过 1 MiB 的 Compose 文件、超 64 KiB 日志行，期望 400 或安全截断而非命令注入/路径穿越；由 Task 6/7/8/9 的校验测试覆盖。
- **daemon.json 异常与部分更新**：非法 JSON、缺失文件、未知键、`registryMirrors: []`、全空 `proxies`、无变化 PATCH、重启失败回滚；期望不丢未知键、不误重启 docker、失败恢复旧文件；由 Task 3/4 测试覆盖。
- **资源与并发清理**：exec 会话过期/归属校验、WS 关闭时关闭 Docker 流与子进程、并发 WS 写帧互斥；由 Task 7/9 的 TTL、归属、并发测试覆盖。

---

### Task 1: ffos manifest v2 与 `docker` 权限校验

**Files:**
- Modify: `../ffos/internal/apps/manifest.go`
- Modify: `../ffos/internal/apps/manifest_test.go`
- Modify: `../ffos/docs/app-dev/manifest.schema.json`

**Interfaces:**
- Consumes: `ParseManifest([]byte) (Manifest, error)`、`ValidateManifest(Manifest) error`、`ErrInvalid`
- Produces: `Manifest.Permissions []string`（json `"permissions,omitempty"`）、`const PermissionDocker = "docker"`；`schemaVersion` 允许 `1|2`：v1 不允许 `permissions`，v2 允许 `permissions` 子集 `{"docker"}`（必须带 `service`，不可重复）。

- [ ] **Step 1: 写失败测试**

在 `../ffos/internal/apps/manifest_test.go` 修改现有 case `"schema version"` 的非法值从 `2` 改为 `3`（2 将成为合法版本），并新增：

```go
func TestParseManifestV2Permissions(t *testing.T) {
	v2 := `{"schemaVersion":2,"id":"com.ffos.docker","name":"Docker 管理","version":"0.1.0","icon":"icon.svg","entry":{"type":"iframe"},"permissions":["docker"],"service":{"command":["bin/server"]}}`
	m, err := ParseManifest([]byte(v2))
	if err != nil { t.Fatalf("ParseManifest v2: %v", err) }
	if len(m.Permissions) != 1 || m.Permissions[0] != PermissionDocker {
		t.Fatalf("permissions = %v", m.Permissions)
	}
}
```

在 `TestValidateManifestRejectsInvalid` 的 `cases` 增加：`v1 permissions`（`SchemaVersion=1` + `Permissions: []string{"docker"}` + 有 service）、`v2 static permissions`（静态应用带权限）、`v2 unknown permission`（`[]string{"net"}`）、`v2 duplicate permission`（`[]string{"docker","docker"}`）均期望 error。

- [ ] **Step 2: 运行确认失败**

Run: `cd ../ffos && go test ./internal/apps -run 'TestParseValidManifests|TestValidateManifestRejectsInvalid|TestParseManifestV2Permissions' -v`
Expected: FAIL（`unknown field "permissions"` 或 `PermissionDocker` 未定义）。

- [ ] **Step 3: 实现校验**

`manifest.go`：为 `Manifest` 增加 `Permissions []string`；在 `ValidateManifest` 允许 `SchemaVersion` 为 1 或 2；v1 且 `len(Permissions)>0` 返回 `ErrInvalid`；v2 校验每个权限属于 `{"docker"}`、无重复、且 `m.Service != nil`；空切片按未声明处理。`ParseManifest` 的 `DisallowUnknownFields` 保持。

同步 `manifest.schema.json`：`schemaVersion` 的 `const` 改为 `enum: [1, 2]`；`properties` 增加 `permissions`（array、uniqueItems、items enum `["docker"]`）；用 `allOf`/`if-then` 表达 v1 禁止**非空** `permissions`（空数组视同未声明）、`permissions` **非空**时必须有 `service`；更新 `description`。

同步 `../ffos/docs/app-dev/guide.md`（manifest 字段表新增 `permissions` 行与示例）与 `../ffos/docs/app-dev/independent-project.md`（validate/pack 规则提到 v2 与 permissions）。

- [ ] **Step 4: 运行确认通过**

Run: `cd ../ffos && go test ./internal/apps -run 'TestParseValidManifests|TestValidateManifestRejectsInvalid|TestParseManifestV2Permissions' -v`
Expected: PASS。

- [ ] **Step 5: Commit（需用户允许）**

`git -C ../ffos add internal/apps/manifest.go internal/apps/manifest_test.go docs/app-dev/manifest.schema.json docs/app-dev/guide.md docs/app-dev/independent-project.md && git -C ../ffos commit -m "feat(apps): 支持 manifest v2 与 docker 权限声明"`

---

### Task 2: ffos 安装前置校验、systemd docker 组与 HTTP 错误映射

**Files:**
- Modify: `../ffos/internal/apps/manager.go`
- Modify: `../ffos/internal/httpapi/apps_handlers.go`
- Create: `../ffos/internal/apps/docker_permission_test.go`
- Modify: `../ffos/internal/httpapi/apps_handlers_test.go`

**Interfaces:**
- Consumes: Task 1 的 `Manifest.Permissions`、`PermissionDocker`；现有 `ManagerOptions`、`renderUnit`、`writeAppsError`
- Produces: `ErrDockerUnavailable` 哨兵；`ManagerOptions.DockerPrereq func() error`（nil 时默认检查 `docker` 组存在且 `/var/run/docker.sock` 为 socket）；`renderUnit` 对有 docker 权限的单元追加 `After=network.target docker.service` 与 `SupplementaryGroups=docker`；HTTP 层 `ErrDockerUnavailable` → `409 APP_DOCKER_UNAVAILABLE`。

- [ ] **Step 1: 写失败测试**

`../ffos/internal/apps/docker_permission_test.go`（`package apps`）：
- `TestRenderUnitDockerPermission`：构造含 `Permissions: []string{"docker"}` 的 v2 服务 manifest，调用 `renderUnit`，断言输出含 `After=network.target docker.service\n` 与 `SupplementaryGroups=docker\n`；同文件断言无权限 manifest 的 unit 不含这两行。
- `TestInstallDockerPermissionPrereqFailure`：用 `newManagerTestEnv` 创建环境后以 `ManagerOptions{..., DockerPrereq: func() error { return ErrDockerUnavailable }}` 新建 manager；上传带 v2 permissions 的测试包并 `Install`；断言 `errors.Is(err, ErrDockerUnavailable)`，且 `appsDir/dataDir/unitDir` 未创建任何应用文件/目录。
- `TestInstallDockerPermissionSuccess`：同上但 `DockerPrereq` 返回 nil；断言安装成功且写入的 unit 含 `SupplementaryGroups=docker`。

`../ffos/internal/httpapi/apps_handlers_test.go` 新增 `TestInstallDockerPermissionHTTPMapping`：用 `apps.NewManager` 注入 `DockerPrereq` 返回 `apps.ErrDockerUnavailable`，`buildAppPackage` 上传含 `permissions:["docker"]` 的 v2 manifest 包，断言 `POST /api/v1/apps/install` 返回 409 且 error code 为 `APP_DOCKER_UNAVAILABLE`。

- [ ] **Step 2: 运行确认失败**

Run: `cd ../ffos && go test ./internal/apps ./internal/httpapi -run 'TestRenderUnitDockerPermission|TestInstallDockerPermission|TestInstallDockerPermissionHTTPMapping' -v`
Expected: FAIL（未定义符号/无权限行/无映射）。

- [ ] **Step 3: 实现**

`manager.go`：增加 `ErrDockerUnavailable = errors.New("docker permission unavailable")`；`ManagerOptions` 增加 `DockerPrereq func() error`；新增 `func defaultDockerPrereq() error`：`user.LookupGroup("docker")` 失败或 `os.Stat("/var/run/docker.sock")` 失败或 `info.Mode()&os.ModeSocket == 0` 时返回 `fmt.Errorf("%w: ...", ErrDockerUnavailable)`。新增 `func (m *Manager) checkPermissions(manifest Manifest) error`：仅当含 `docker` 权限时调用 prereq；在 `Install` 中解析并校验 manifest 之后、创建任何目录/用户/文件之前调用。

`renderUnit`：当权限含 `docker` 时，`After=` 写 `After=network.target docker.service`，并在 `User=` 后追加 `SupplementaryGroups=docker`；无权限保持原输出。

`internal/httpapi/apps_handlers.go` 的 `writeAppsError` 增加 `errors.Is(err, apps.ErrDockerUnavailable)` → `writeError(w, http.StatusConflict, "APP_DOCKER_UNAVAILABLE", "docker group or socket unavailable")`。

在 `../ffos/docs/app-dev/guide.md` 的权限说明中写清系统要求（`docker` 组存在且 `/var/run/docker.sock` 可达）与 `APP_DOCKER_UNAVAILABLE`。

- [ ] **Step 4: 运行确认通过**

Run: `cd ../ffos && go test ./internal/apps ./internal/httpapi -run 'TestRenderUnitDockerPermission|TestInstallDockerPermissionPrereqFailure|TestInstallDockerPermissionSuccess|TestInstallDockerPermissionHTTPMapping' -v`
Expected: PASS。

- [ ] **Step 5: Commit（需用户允许）**

`git -C ../ffos add internal/apps/manager.go internal/apps/docker_permission_test.go internal/httpapi/apps_handlers.go internal/httpapi/apps_handlers_test.go docs/app-dev/guide.md && git -C ../ffos commit -m "feat(apps): docker 权限安装校验与 systemd 组注入"`

---

### Task 3: ffos `internal/dockerdaemon` 存储包

**Files:**
- Create: `../ffos/internal/dockerdaemon/daemon.go`
- Create: `../ffos/internal/dockerdaemon/daemon_test.go`

**Interfaces:**
- Consumes: 无（新包）
- Produces:
```go
var ErrInvalid, ErrReadFailed, ErrApplyFailed, ErrRestartFailed error
type Proxies struct { HTTPProxy string `json:"http-proxy"`; HTTPSProxy string `json:"https-proxy"`; NoProxy string `json:"no-proxy"` }
type Settings struct { RegistryMirrors []string `json:"registryMirrors"`; Proxies Proxies `json:"proxies"`; DataRoot string `json:"dataRoot"`; LiveRestore bool `json:"liveRestore"` }
type Patch struct { RegistryMirrors *[]string `json:"registryMirrors,omitempty"`; Proxies *Proxies `json:"proxies,omitempty"`; DataRoot *string `json:"dataRoot,omitempty"`; LiveRestore *bool `json:"liveRestore,omitempty"` }
type Status struct { Active bool `json:"active"` }
type Runner interface { Run(ctx context.Context, name string, args ...string) ([]byte, error) }
type ExecRunner struct{}
func New(path string, runner Runner) *Store
func (s *Store) Get(ctx context.Context) (Settings, Status, error)
func (s *Store) Patch(ctx context.Context, p Patch) (settings Settings, status Status, changed bool, err error)
```

- [ ] **Step 1: 写失败测试**

`daemon_test.go`（`package dockerdaemon`，用 `fakeRunner` 记录调用参数/可注入错误）覆盖：
`TestGetMissingFileDefaults`（文件不存在 → 返回零值 Settings、`status.Active` 按 fakeRunner 输出、无错误）；
`TestGetInvalidJSONReturnsReadFailed`（写入 `{bad` → `errors.Is(err, ErrReadFailed)`）；
`TestPatchUpdatesWhitelistAndPreservesUnknown`（原文件含 `{"log-driver":"json-file","registry-mirrors":["old"]}`；Patch 设置 mirrors + liveRestore=false；断言 `log-driver` 保留、`registry-mirrors` 为新值、`live-restore` 为 false、`.bak` 等于原内容、runner 调到 `systemctl restart docker`、返回 `changed==true`）；
`TestPatchEmptyDeletesKeys`（`registryMirrors: []` 删除 `registry-mirrors`；proxies 三项空删除 `proxies`）；
`TestPatchDuplicateProxiesReplaced`（只传 `http-proxy` 时 `proxies` 仅含 `http-proxy`）；
`TestPatchNoChangeSkipsRestart`（提交与现值相同 → `changed==false`、runner 未被调用、文件内容不变）；
`TestPatchValidation`（非 http(s) 镜像源、dataRoot 相对路径/含 `..`、非法代理 URL → `errors.Is(err, ErrInvalid)` 且文件不变）；
`TestPatchRestartFailureRollsBack`（runner 在 restart 时返回错误 → `ErrRestartFailed`，文件恢复为旧内容；原文件不存在时被移除）；
`TestPatchRestartFailureAfterEmptyConfig`（覆盖原不存在时回滚删除）。

- [ ] **Step 2: 运行确认失败**

Run: `cd ../ffos && go test ./internal/dockerdaemon -v`
Expected: FAIL（包/符号不存在）。

- [ ] **Step 3: 实现**

按 Interfaces 定义包。`Get`：读文件（`os.IsNotExist` 按 `{}`）；JSON 解码失败返回 `ErrReadFailed`；提取白名单键生成 `Settings`（缺省值：空切片、空字符串、false）；`status.Active` 运行 `systemctl is-active docker`，退出成功且输出 trim 等于 `active` 才为 true，失败输出 false（不报错）。

`Patch`：先 `validatePatch(p)`（镜像源 ≤32 项且为 http/https URL 带 host；代理每项为空或 http/https/socks5 URL，no-proxy 无空白控制字符；dataRoot 为绝对路径、`filepath.Clean(v)==v`、无 `..`、非空；未知字段由 HTTP 层 strict decode 拒绝）；读取现有文件 `map[string]json.RawMessage`（缺失 `{}`，非法 JSON → `ErrReadFailed`）；按 Task 描述更新白名单键（空镜像源/全空代理删键，liveRestore 显式写 true/false）；用语义比较（解析前后 `Settings` 相等即无变化）决定是否写入；无变化直接返回（changed=false）；有变化则备份 `.bak`、写同目录临时文件、`chmod 0644`、`fsync`、`rename`；写失败返回 `ErrApplyFailed`；调用 `systemctl restart docker`，失败恢复旧文件（或删除新建文件）并返回 `ErrRestartFailed`；成功返回新 `Settings`、`Status`、`changed=true`。

`ExecRunner.Run` 用 `exec.CommandContext` 执行并返回合并输出；`Store` runner 为 nil 时使用 `ExecRunner{}`。

- [ ] **Step 4: 运行确认通过**

Run: `cd ../ffos && go test ./internal/dockerdaemon -v`
Expected: PASS。

- [ ] **Step 5: Commit（需用户允许）**

`git -C ../ffos add internal/dockerdaemon/daemon.go internal/dockerdaemon/daemon_test.go && git -C ../ffos commit -m "feat(dockerdaemon): 新增 daemon.json 白名单读写与重启"`

---

### Task 4: ffos httpapi Docker 设置 API

**Files:**
- Create: `../ffos/internal/httpapi/docker_handlers.go`
- Create: `../ffos/internal/httpapi/docker_handlers_test.go`
- Modify: `../ffos/internal/httpapi/server.go`

**Interfaces:**
- Consumes: Task 3 的 `dockerdaemon.Store`、`Settings`、`Patch`、`Status`、错误哨兵
- Produces: `Server.dockerDaemon *dockerdaemon.Store`；`func WithDockerDaemon(s *dockerdaemon.Store) ServerOption`；路由 `GET /api/v1/docker/settings`（requireAdmin）与 `PATCH /api/v1/docker/settings`（requireAdmin + requireCSRF）；响应 `{"settings":{...},"status":{"active":bool}}`。

- [ ] **Step 1: 写失败测试**

`docker_handlers_test.go`（`package httpapi_test`）新增 helper 创建 temp `daemon.json` 路径 + `fakeDockerDaemonRunner`（实现 `dockerdaemon.Runner`），用 `newEnvWithOpts(t, nil, httpapi.WithDockerDaemon(dockerdaemon.New(path, runner)))` 建环境并 `env.setupAdmin()`：
- `TestDockerSettingsRequiresAdmin`：未登录 401；普通用户（`createUserViaAPI` + `env.login`）401/403。
- `TestDockerSettingsGetDefaultsAndActive`：文件缺失时 GET 200，`settings.registryMirrors` 为空数组，`dataRoot` 为空，`status.active` 来自 fakeRunner；文件内容为非法 JSON 时 GET 返回 500 `DOCKER_SETTINGS_READ_FAILED`。
- `TestDockerSettingsPatchRequiresCSRFAndValidates`：缺 CSRF → 403 `CSRF_INVALID`；非法 JSON / 未知字段 / 非法字段值 → 400 `DOCKER_SETTINGS_INVALID`。
- `TestDockerSettingsPatchSuccessAndAudit`：PATCH `{"registryMirrors":["https://docker.fnnas.com"],"liveRestore":true}` → 200 且响应含新 settings；daemon.json 更新且未知键保留；audit 新增 `docker.settings.update` 记录（按现有 audit 测试查询方式）。
- `TestDockerSettingsPatchRestartFailure`：fakeRunner 对 `systemctl restart docker` 返回错误 → 500 `DOCKER_RESTART_FAILED`，文件恢复。
- `TestDockerSettingsPatchNoChange`：重复提交相同值 → 200 且未调用 restart。

- [ ] **Step 2: 运行确认失败**

Run: `cd ../ffos && go test ./internal/httpapi -run 'TestDockerSettings' -v`
Expected: FAIL（路由未注册/类型不存在）。

- [ ] **Step 3: 实现**

`server.go`：`Server` 增加 `dockerDaemon *dockerdaemon.Store`；`NewServer` 默认 `dockerdaemon.New("/etc/docker/daemon.json", dockerdaemon.ExecRunner{})`；增加 `WithDockerDaemon` option（nil 忽略）；`routes()` 注册两条路由。

`docker_handlers.go`：
- `handleGetDockerSettings`：调用 `Get`；`ErrReadFailed` → 500 `DOCKER_SETTINGS_READ_FAILED`；其它错误 → 500 `INTERNAL`；200 返回 `{settings,status}`。
- `handlePatchDockerSettings`：`http.MaxBytesReader` 1 MiB + `json.Decoder.DisallowUnknownFields` 解到 `dockerdaemon.Patch`（任何解码错误 → 400 `DOCKER_SETTINGS_INVALID`）；调用 `Patch`；按 `errors.Is` 映射：`ErrInvalid`→400 `DOCKER_SETTINGS_INVALID`，`ErrReadFailed`→500 `DOCKER_SETTINGS_READ_FAILED`，`ErrApplyFailed`→500 `DOCKER_SETTINGS_APPLY_FAILED`，`ErrRestartFailed`→500 `DOCKER_RESTART_FAILED`。
- 审计：成功且 `changed` 时 `s.auditFromRequest(r, "docker.settings.update", "docker", "ok", changedKeys(p))`（detail 为逗号分隔键名，不含 URL/凭据）；`ErrApplyFailed`/`ErrRestartFailed` 时记录 result `fail` 同类 detail。成功 200 返回 `{settings,status}`。

- [ ] **Step 4: 运行确认通过**

Run: `cd ../ffos && go test ./internal/httpapi -run 'TestDockerSettings' -v`
Expected: PASS。再跑受影响包回归：`go test ./internal/apps ./internal/httpapi ./internal/dockerdaemon`。

- [ ] **Step 5: Commit（需用户允许）**

`git -C ../ffos add internal/httpapi/docker_handlers.go internal/httpapi/docker_handlers_test.go internal/httpapi/server.go && git -C ../ffos commit -m "feat(httpapi): 新增管理员 Docker 设置 API"`

---

### Task 5: ffos_docker 后端基础（module/manifest/鉴权/Docker 客户端/系统信息）

**Files:**
- Modify: `go.mod`、`manifest.json`
- Rewrite: `server/main.go`、`server/main_test.go`（替换模板示例；`Makefile` 由 Task 11 统一重写）
- Create: `server/app.go`、`server/auth.go`、`server/respond.go`、`server/dockerclient.go`、`server/system.go`、`server/app_test.go`、`server/dockerclient_test.go`

**Interfaces:**
- Consumes: 无（应用起点）
- Produces:
```go
type DockerAPI interface {
    Get(ctx context.Context, path string, out any) error
    Post(ctx context.Context, path string, body any, out any) error
    Delete(ctx context.Context, path string, out any) error
    Stream(ctx context.Context, method, path string, body any) (*http.Response, error)
    ApiVersion(ctx context.Context) (string, error)
}
type DockerHTTPError struct { StatusCode int; Message string }
type AppOption func(*App)
func NewApp(docker DockerAPI, dataDir, uiDir string, opts ...AppOption) *App
func (a *App) Handler() http.Handler
func NewDockerClient(socketPath string) *DockerClient
func newDockerClientWithBaseURL(baseURL string, hc *http.Client) *DockerClient // 测试用
func (c *DockerClient) Ping(ctx context.Context) (string, error)
func (c *DockerClient) ApiVersion(ctx context.Context) (string, error)
```
（Task 6–9 的 fake `DockerAPI` 需要实现 `ApiVersion`，可返回固定 `"1.51"`。）
`App` 提供 `handler routes`：`GET /api/system/info`（管理员）、静态资源托管（`ui/`，SPA 回退 `ui/index.html`）。`main.go` 读取 `FFOS_APP_SOCKET`（优先）、`FFOS_APP_PORT`、`FFOS_APP_DATA_DIR`、`FFOS_DOCKER_SOCKET`（默认 `/var/run/docker.sock`），监听对应地址/端口（未设置时 `127.0.0.1:18090`）。

- [ ] **Step 1: 写失败测试**

`server/dockerclient_test.go`：
- `TestDockerClientNegotiatesVersionAndBuildsRequest`：`httptest.NewServer` 假 Docker 处理 `/ _ping` 返回头 `API-Version: 1.51`（实际路径 `/ _ping` 去掉空格），`/v1.51/info` 返回 `{"ServerVersion":"29.1.3"}`；构造 `newDockerClientWithBaseURL(srv.URL, srv.Client())`；调用 `Get("/info", &out)` 断言请求路径为 `/v1.51/info` 且值解码正确。
- `TestDockerClientErrorMapping`：假 Docker 对 `/containers/x` 返回 404/409/400/500；断言 `Get` 返回 `*DockerHTTPError` 且 `StatusCode` 正确；连接被关闭的 URL 返回非 nil error（供 `dockerError` 映射 503）。
- `TestSystemInfoHandler`：用 fake `DockerAPI` 返回 `/info` 固定 JSON，请求带 `X-Ffos-User: admin`、`X-Ffos-Role: admin` 得到 200 与 `dockerVersion/apiVersion/rootDir/storageDriver/registryMirrors` 字段（`apiVersion` 为客户端协商版本或 `info.ServerVersion` 对应值，按设计取 `API-Version` 字段）。

`server/app_test.go`：
- `TestRequireAdmin`：无头 → 401 `AUTH_REQUIRED`；`X-Ffos-Role: user` → 403 `FORBIDDEN`；缺 `X-Ffos-User` → 401；admin → 200；伪造的 `X-Ffos-User` 无 Role 被拒。
- `TestStaticSPAFallbackAndSubpath`：请求 `/`、`/assets/x.js`、未知路由 `/containers` 均能返回预期（index.html 或文件）；`/api/unknown` 返回 404 JSON，不回退 HTML；含 `..` 路径不读越界文件。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./server -run 'TestDockerClient|TestSystemInfo|TestRequireAdmin|TestStaticSPA' -v`
Expected: FAIL（新符号不存在）。

- [ ] **Step 3: 实现**

- `go.mod`：`module github.com/wangwrvip/ffos_docker`，`go 1.22`，引入 `github.com/gorilla/websocket v1.5.3`（`go mod tidy` 生成 `go.sum`）。
- `manifest.json`：写入 Global Constraints 的 v2 manifest（含 `permissions:["docker"]`）。
- `auth.go`：`requireAdmin(next http.HandlerFunc) http.HandlerFunc` 按上述头校验返回 401 `AUTH_REQUIRED`/403 `FORBIDDEN`，并把用户名放 context（`withUser`/`userFromContext`）。
- `respond.go`：`writeJSON`、`writeError`（统一 `{"error":{code,message}}`）、`decodeJSON`（`http.MaxBytesReader` 1 MiB + `DisallowUnknownFields`）、`dockerError`（按 Global Constraints 映射；`DockerHTTPError` 的 Docker message 作为 message；连接错误 → 503 `DOCKER_UNAVAILABLE`）。
- `dockerclient.go`：`DockerClient` 持有 socketPath/baseURL、`*http.Client`、apiVersion（mutex 保护）；`NewDockerClient` 用 `http.Transport{DialContext: Unix socket}`；`newDockerClientWithBaseURL` 供测试；`apiVersionPrefix(ctx)` 调 `/ _ping` 读响应头 `API-Version`（失败返回 error）并缓存；`do(ctx, method, path, body)` 构造请求（JSON body，`Content-Type: application/json`），非 2xx 读取 body 并返回 `*DockerHTTPError`；`Get/Post/Delete` 解码 JSON 到 out（空响应允许）；`Stream` 使用无超时的 client（或 `http.Client` 复用 transport，context 控制）返回原始 `*http.Response`，非 2xx 返回 `*DockerHTTPError`。
- `system.go`：`handleSystemInfo` 调用 `Get("/info", &info)`，映射为设计定义的 JSON 字段（`dockerVersion`, `apiVersion`, `os`, `arch`, `rootDir`, `storageDriver`, `containers`, `containersRunning`, `images`, `registryMirrors`）；其中 `apiVersion` 取 `DockerClient` 协商到的版本（可加 `DockerClient.ApiVersion(ctx)` 方法）。
- `app.go`：`App` 结构（`docker DockerAPI`、`dataDir`、`uiDir`、路由 mux、后续扩展字段）；`Handler()` 返回带路由与静态处理的 handler；静态文件只读 `uiDir` 下文件，拒绝路径穿越；非 `/api/` 且文件不存在时回退 `ui/index.html`（读取失败返回 404 文本/JSON）。
- `main.go`：初始化流程如 Interfaces；未设 `FFOS_APP_SOCKET` 且未设端口则默认 `127.0.0.1:18090`；Unix socket 启动前 `os.MkdirAll(filepath.Dir(sock), 0o755)` 与 `os.Remove(sock)`；错误用 `log.Fatalf`。

- [ ] **Step 4: 运行确认通过**

Run: `gofmt -l server && go test ./server -v && go vet ./...`
Expected: `gofmt -l` 无输出；测试 PASS。

- [ ] **Step 5: Commit（需用户允许）**

`git add go.mod go.sum manifest.json server && git commit -m "feat(server): 应用基础、管理员鉴权与 Docker 客户端"`

---

### Task 6: 容器 REST 接口

**Files:**
- Create: `server/containers.go`、`server/containers_test.go`
- Modify: `server/app.go`（注册路由）

**Interfaces:**
- Consumes: Task 5 的 `DockerAPI`、`decodeJSON`、`writeJSON`、`dockerError`、`requireAdmin`
- Produces（JSON 字段名是前端契约）：
  - `GET /api/containers?all=1` → `[]ContainerSummary{id,name,image,imageId,command,state,status,created,ports[{ip,privatePort,publicPort,type}],labels,composeProject}`
  - `GET /api/containers/{id}` → `ContainerDetail{id,name,image,imageId,created,state{running,status,exitCode,startedAt,finishedAt},config{env,cmd,entrypoint,labels},mounts[{source,destination,mode,rw}],networks[{name,ipAddress}]}`
  - `POST /api/containers` body `{name,image,cmd?,entrypoint?,env?,ports?,volumes?,restartPolicy?,network?,labels?,memory?,nanoCpus?}` → `{id}`
  - `POST /api/containers/{id}/start|stop|restart` → 204；`stop`/`restart` 支持 `?t=<秒>`（0–300）
  - `DELETE /api/containers/{id}?force=0|1` → 204
  - `GET /api/containers/{id}/stats` → `{cpuPercent,memoryUsage,memoryLimit,memoryPercent,networkRx,networkTx,blockRead,blockWrite,pids}`

- [ ] **Step 1: 写失败测试**

`containers_test.go`：fake `DockerAPI` 记录调用方法/路径/body；测试：
- `TestListContainersMapping`（fake 返回两条含 Names/Ports/Labels/com.docker.compose.project → 断言归一化结果与 name 去前导 `/`；`all=0` 时路径不含 `all=1`）。
- `TestInspectContainerMapping`（fake inspect JSON → 断言节选字段、mounts、networks、tty 不影响）。
- `TestCreateContainerValidationAndMapping`（合法请求断言 Docker 路径 `/containers/create?name=web` 与 body 中 `Image/Cmd/PortBindings/Binds/RestartPolicy/NetworkingConfig` 映射；非法 name（含 `/`）、非法 image、非法端口（0/70000）、相对 volume 路径返回 400 `BAD_REQUEST` 且不调用 Docker）。
- `TestContainerActionsAndRemove`（断言 start/stop/restart/delete 的 Docker method/path/query 与 204 响应；非法 action 404/405 由路由控制）。
- `TestContainerStatsCalculation`（用固定 stats JSON，断言 CPU%、内存、网络 rx/tx、块 IO、pids 的数值公式）。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./server -run 'TestListContainers|TestInspectContainer|TestCreateContainer|TestContainerActions|TestContainerStats' -v`
Expected: FAIL。

- [ ] **Step 3: 实现**

`containers.go`：定义请求/响应结构体与解码辅助（Docker 字段用独立 struct，JSON tag 对应 `Id`/`Names`/`Image`/`ImageID`/`Command`/`State`/`Status`/`Created`/`Ports`/`Labels` 等）；路由注册在 `app.go`：
`GET /api/containers`、`POST /api/containers`、`GET /api/containers/{id}`、`POST /api/containers/{id}/{action}`（处理函数内仅允许 start/stop/restart，否则 404 `NOT_FOUND`）、`DELETE /api/containers/{id}`、`GET /api/containers/{id}/stats`。所有 handler 包 `a.requireAdmin(...)`。路径参数校验 `idRe = ^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`。
创建映射：`ExposedPorts` 按 `containerPort + "/" + protocol`（默认 `tcp`）；`HostConfig.PortBindings` 同键值为 `{HostIp, HostPort}`；`Binds` 为 `hostPath + ":" + containerPath + (":ro" 当 readOnly)`；`RestartPolicy {Name: restartPolicy 或 "no", MaximumRetryCount: 0}`（仅允许 `no/always/on-failure/unless-stopped`）；`NetworkMode` 不设，非空 network 时写 `NetworkingConfig.EndpointsConfig[name] = {}`；`Memory`、`NanoCpus` 透传；`Env` 逐项校验 `KEY=VALUE`。成功返回 `{"id": dockerResp.Id}`（201）。
Stats：GET `/containers/{id}/stats?stream=false`；`cpuPercent = (cpuDelta/systemDelta)*onlineCPUs*100`（systemDelta<=0 时为 0）；内存取 `memory_stats.usage - memory_stats.stats.cache`（缺失 cache 用 usage）与 `limit`，`memoryPercent = usage/limit*100`；`networkRx/networkTx` 为 `networks` 各接口 `rx_bytes/tx_bytes` 求和；`blockRead/blockWrite` 来自 `blkio_stats.io_service_bytes_recursive` 中 op 为 read/write 求和；`pids` 取 `pids_stats.current`。
`dockerError`：Docker 304（not modified，例如容器未运行）映射 409 `CONFLICT`。

- [ ] **Step 4: 运行确认通过**

Run: `gofmt -l server && go test ./server -v`
Expected: PASS。

- [ ] **Step 5: Commit（需用户允许）**

`git add server/containers.go server/containers_test.go server/app.go && git commit -m "feat(server): 容器管理 REST 接口"`

---

### Task 7: 日志流与 exec 终端 WebSocket

**Files:**
- Create: `server/ws.go`、`server/stream.go`、`server/logs.go`、`server/exec.go`、`server/logs_test.go`、`server/exec_test.go`
- Modify: `server/app.go`、`server/dockerclient.go`（新增 ExecAttach/ExecResize、ExecAPI）

**Interfaces:**
- Consumes: Task 5 的 `DockerAPI`、`DockerClient`、`requireAdmin`；Task 6 的容器 id 校验
- Produces:
```go
type ExecAPI interface {
    ExecAttach(ctx context.Context, execID string, tty bool) (*ExecStream, error)
    ExecResize(ctx context.Context, execID string, rows, cols int) error
}
type ExecStream struct { /* rwc io.ReadWriteCloser; reader *bufio.Reader; tty bool */ }
func (s *ExecStream) Read(p []byte) (int, error)
func (s *ExecStream) Write(p []byte) (int, error)
func (s *ExecStream) Close() error
type ExecRegistry struct { ttl time.Duration; now func() time.Time }
func newExecRegistry(ttl time.Duration, now func() time.Time) *ExecRegistry
func (r *ExecRegistry) Add(s ExecSession)
func (r *ExecRegistry) Get(id string) (ExecSession, bool)
func (r *ExecRegistry) Delete(id string)
func WithExecAPI(e ExecAPI) AppOption
```
- WS 协议：
  - 日志 `WS /api/containers/{id}/logs?follow=1&tail=200&timestamps=0&stdout=1&stderr=1`：server→client `{"type":"log","stream":"stdout|stderr","text":"..."}` / `{"type":"error","code","message"}` / `{"type":"end"}`。
  - exec 创建 `POST /api/containers/{id}/exec` body `{"cmd":["/bin/sh"],"tty":true,"env":[]}` → `{"id":"<execId>"}`。
  - exec `WS /api/exec/{execId}`：client→server `{"type":"input","data":"..."}`、`{"type":"resize","cols":80,"rows":24}`、`{"type":"close"}`；server→client `{"type":"output","stream":"stdout|stderr","data":"..."}`、`{"type":"exit","code":0}`、`{"type":"error","code","message"}`。

- [ ] **Step 1: 写失败测试**

`logs_test.go`：
- `TestLogsWSStreamsLines`：fake DockerAPI 的 `Stream` 返回带 Docker 8 字节多路复用头的 stdout/stderr 流（两行 stdout、一行 stderr）；建 `httptest.NewServer(app.Handler())`，用 gorilla websocket 客户端带 admin 头连接 `/api/containers/c1/logs?follow=1&tail=10`；断言收到 3 条 `log` 消息且 stream/text 正确、最后收到 `end`。
- `TestLogsWSExitsProperlyOnDaemonError`：fake `Stream` 返回连接错误/关闭；断言收到 `error` 消息或正常 `end`，连接关闭且测试超时内结束。
- `TestLogLineTruncation`：喂入 70 KiB 行，断言输出行长度 ≤ 65536 且 WS 不挂死。
- `TestLogsTTYRawStream`：容器 inspect 返回 `Config.Tty=true`，fake 返回原始文本流；断言 stream 全为 `stdout`。

`exec_test.go`：
- `TestExecRegistryTTLAndOwner`：Add 后 Get 命中；时间前进超过 TTL 后 `Get` 不命中；Delete 生效。
- `TestExecCreateValidation`：cmd 为空/含空字符串 → 400；合法请求断言 Docker `POST /containers/c1/exec` body 含 `AttachStdout/AttachStderr/Tty/Cmd`，返回 `{"id":"e1"}` 且注册表存在。
- `TestExecWSBidirectional`：fake ExecAPI 的 `ExecAttach` 返回以 `net.Pipe` 构造的 `*ExecStream`；WS 连接 `GET /api/exec/e1` 带 admin 头；发送 `{"type":"input","data":"ls\n"}` 断言 pipe 读端收到 `ls\n`；pipe 写端写 `ok\n` 断言 WS 收到 output；发送 resize 断言 fake `ExecResize` 收到 (24,80)；关闭客户端后服务端流/goroutine 退出（用 channel 或超时断言），并断言注册表被删除。
- `TestExecWSRejectsUnknownOrForeignSession`：不存在的 execId → 404；其他 owner 的会话 → 403。
- `TestDockerClientExecAttachUpgrade`：本机 TCP 假服务器读取 `POST /v1.51/exec/e1/start` 后回 `HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n` 再 echo；断言 `ExecAttach` 返回流可读写。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./server -run 'TestLogs|TestExec|TestDockerClientExecAttach' -v`
Expected: FAIL。

- [ ] **Step 3: 实现**

- `ws.go`：`upgradeWS(w, r) (*websocket.Conn, bool)`（`websocket.Upgrader{CheckOrigin: func(...) bool { return true }}`；升级前已完成 admin 校验；升级失败写错误并返回 false）；写帧统一用带 mutex 的 `wsWriter` 类型，避免并发写。
- `stream.go`：`demuxDockerStream(r io.Reader, tty bool, emit func(stream string, data []byte) error) error`：tty=true 时循环读 buffer 按 `stdout` 触发；否则读 8 字节头（字节 0 为 1/2、字节 4–7 大端长度），循环读 payload 触发；`lineSplitter` 按 `\n` 切行，保留/去掉 `\r`，单行超过 65536 字节截断后 emit，避免 buffer 无限增长。
- `logs.go`：`handleContainerLogsWS` 解析校验 query（tail 0–5000 默认 200，follow/timestamps/stdout/stderr 布尔默认 0/0/1/1）；先 `Get("/containers/{id}/json", &inspect)` 取 `Config.Tty`（失败走 `dockerError` 并在已升级时发 `{"type":"error"...}`）；`Stream(ctx, GET, logsPath, nil)`；用 `lineSplitter` + `wsWriter` 发送逐行 JSON；结束或出错发 `end`/`error` 后关闭；ctx 在 WS 读循环退出时取消并关闭 response body。query 参数 `stdout=0` 时 Docker 路径传 `stdout=0`。
- `exec.go`：定义 `ExecSession{ExecID, ContainerID, Owner string; TTY bool; Created time.Time}`；`ExecRegistry` 用 mutex + map，`Get` 时清理过期；`App` 增加 `execs ExecAPI`、`execRegistry *ExecRegistry`（`NewApp` 默认 `newExecRegistry(time.Hour, time.Now)`）、`WithExecAPI`。`handleExecCreate`：校验容器 id 与请求（cmd 非空且每个参数非空、tty/env 合法），Docker `Post("/containers/{id}/exec", {AttachStdout:true, AttachStderr:true, Tty:req.TTY, Cmd:req.Cmd, Env:req.Env}, &resp)`，注册（Owner 取 `userFromContext`）并返回 `{id: resp.ID}`（201）。`handleExecWS`：校验路径 execId 格式，查注册表与 owner（无 → 404 `EXEC_NOT_FOUND`；owner 不匹配 → 403 `FORBIDDEN`）；`upgradeWS`；`ExecAttach`（失败发 error 并关闭；若 `execs==nil` 提前 503 `EXEC_UNAVAILABLE`）；起 goroutine 读流（tty 模式直接读 chunks；否则 demuxDockerStream）→ 写 `output` 帧；读 WS 循环处理 input（写 stream）、resize（`ExecResize`，失败发 error 帧但继续）、close/断开（返回并关闭 stream、取消 ctx、Delete 注册表）；流 EOF 时通过 `Get("/exec/{id}/json", &info)` 取 `ExitCode`（可选）后发 `{"type":"exit"[, "code": n]}` 并关闭 WS；确保 `defer` 清理。
- `dockerclient.go`：`ExecAttach` 打开原始连接：Unix socket 用 `net.Dial("unix", socketPath)`；测试 baseURL（http://host:port）用 `net.Dial("tcp", u.Host)`；写 HTTP/1.1 请求 `POST {version}/exec/{execID}/start`（`Host: docker`、`Content-Type: application/json`、`Connection: Upgrade`、`Upgrade: tcp`、body `{"Detach":false,"Tty":tty}`）；用 `http.ReadResponse(bufio.NewReader(conn), req)` 校验 `StatusCode == 101`，失败关闭连接并返回 `*DockerHTTPError`；将响应的 buffered reader 与原始 conn 封装进 `*ExecStream{reader, rwc: conn, tty}`。`ExecResize` 用 `Post` 到 `/exec/{execID}/resize?h=<rows>&w=<cols>`（忽略空响应体）。

- [ ] **Step 4: 运行确认通过**

Run: `gofmt -l server && go test ./server -v`
Expected: PASS（含 Race 可选：`go test -race ./server`）。

- [ ] **Step 5: Commit（需用户允许）**

`git add server/ws.go server/stream.go server/logs.go server/exec.go server/logs_test.go server/exec_test.go server/app.go server/dockerclient.go && git commit -m "feat(server): 容器日志流与 exec 终端"`

---

### Task 8: 镜像与网络接口

**Files:**
- Create: `server/images.go`、`server/images_test.go`、`server/networks.go`、`server/networks_test.go`
- Modify: `server/app.go`（注册路由）

**Interfaces:**
- Consumes: Task 5 的 `DockerAPI`、`Stream`、`requireAdmin`、`dockerError`
- Produces:
  - `GET /api/images` → `[]ImageSummary{id,repoTags,repoDigests,size,created,containers}`
  - `WS /api/images/pull?image=<ref>`：server→client `{"type":"progress","status","id","progress","current","total"}`、`{"type":"done"}`、`{"type":"error","code","message"}`
  - `POST /api/images/remove` body `{"id":"<id或引用>","force":false}` → 204
  - `POST /api/images/prune` body `{"all":true}` → `{spaceReclaimed}`
  - `GET /api/networks` → `[]NetworkSummary{id,name,driver,scope,subnet,gateway,containers}`
  - `POST /api/networks` body `{name,driver?,subnet?}` → `{id}`（201）
  - `DELETE /api/networks/{id}` → 204

- [ ] **Step 1: 写失败测试**

`images_test.go`：
- `TestListImages`（fake GET `/images/json` 返回 2 镜像 → 映射字段正确）。
- `TestImagePullWSUsesDockerCreateAndStreamsProgress`（fake `Stream` 断言 method=POST、路径含 `/images/create?fromImage=nginx&tag=latest`；返回 `{"status":"Pull complete","id":"abc","progressDetail":{"current":10,"total":20}}\n` 两行；WS 客户端断言收到 progress 消息和 `done`；另测带 digest `nginx@sha256:...` 时路径 `fromImage=nginx%40sha256...` 且无 tag、无 tag 默认 latest）。
- `TestImagePullWSInvalidRef`（含空格/大写非法引用 → 400 或 WS 错误，按握手前校验返回 400 `BAD_REQUEST`）。
- `TestImageRemoveAndPrune`（remove 断言 DELETE `/images/nginx%3Alatest?force=1`；prune 断言 POST `/images/prune?filters=...` 与响应 `spaceReclaimed`；非法 id → 400）。

`networks_test.go`：
- `TestListNetworks`（fake GET `/networks` 返回带 IPAM.Config/Containers 的 fixture → 映射 subnet/gateway/containers 数量）。
- `TestCreateNetworkValidationAndMapping`（默认 driver bridge；仅 subnet 时 body 含 IPAM.Config Subnet；非法 name/非法 driver/非法 CIDR → 400）。
- `TestDeleteNetwork`（DELETE `/networks/{id}`，204）。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./server -run 'TestListImages|TestImagePull|TestImageRemove|TestListNetworks|TestCreateNetwork|TestDeleteNetwork' -v`
Expected: FAIL。

- [ ] **Step 3: 实现**

`images.go`：
- 路由：`GET /api/images`、`WS /api/images/pull`（GET）、`POST /api/images/remove`、`POST /api/images/prune`。
- 镜像引用校验：`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]*$` 且长度 ≤ 512；`splitImageRef`：包含 `@` 时返回 (ref, "")；否则按最后一个 `/` 之后的 `:` 拆 repo/tag，缺 tag 默认 `latest`。
- pull：先校验 ref（失败 400 `BAD_REQUEST` 不升级）；升级 WS 后 `Stream(ctx, POST, "/images/create?"+url.Values{"fromImage":{repo},"tag":{tag}}.Encode(), nil)`；逐行 `json.Decoder` 解 Docker 事件 `{status,id,progressDetail:{current,total},error}`；error 非空发 `{"type":"error","code":"DOCKER_ERROR","message":error}` 并关闭；否则发 progress（含 current/total 时附上）；EOF 发 `{"type":"done"}`。
- remove：body strict decode；id 非空且满足引用字符集；`Delete(ctx, "/images/"+url.PathEscape(id)+"?force="+boolParam(force), nil)`；成功 204。
- prune：body `{all bool}`；filters JSON：all=true 时 `{"dangling":["false"]}` 否则 `{"dangling":["true"]}`，`url.Values{"filters":{string(filters)}}.Encode()`；`Post("/images/prune?"+q, nil, &resp)`，返回 `{"spaceReclaimed": resp.SpaceReclaimed}`。

`networks.go`：
- 路由：`GET /api/networks`、`POST /api/networks`、`DELETE /api/networks/{id}`。
- list：`Get("/networks", &items)`；映射 `IPAM.Config[0].Subnet/Gateway`（无配置则空串）、`len(Containers)`。
- create：name 校验 `^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`、≤128；driver 缺省 `bridge`，白名单 `bridge|overlay|macvlan|ipvlan`；subnet 非空时 `net.ParseCIDR` 校验；body 为 `{"Name":name,"Driver":driver,"IPAM":{"Config":[{"Subnet":subnet}]}}`（subnet 空时不带 IPAM.Config）；返回 `{"id": resp.ID}` 201。
- delete：id 校验同上；`Delete("/networks/"+id, nil)`；204。

- [ ] **Step 4: 运行确认通过**

Run: `gofmt -l server && go test ./server -v`
Expected: PASS。

- [ ] **Step 5: Commit（需用户允许）**

`git add server/images.go server/images_test.go server/networks.go server/networks_test.go server/app.go && git commit -m "feat(server): 镜像与网络管理接口"`

---

### Task 9: Compose 项目管理

**Files:**
- Create: `server/composecli.go`、`server/compose.go`、`server/compose_test.go`
- Modify: `server/app.go`（注册路由和 ComposeRunner option）

**Interfaces:**
- Consumes: Task 5 的 `DockerAPI`、`requireAdmin`、`dockerError`；Task 7 的 `wsWriter`/`upgradeWS`；Task 6 的容器列表映射
- Produces:
```go
type ComposeResult struct { ExitCode int `json:"exitCode"`; Stdout string `json:"stdout"`; Stderr string `json:"stderr"` }
type ComposeRunner interface {
    Available(ctx context.Context) error
    Run(ctx context.Context, projectDir string, args ...string) (ComposeResult, error)
    StreamLogs(ctx context.Context, projectDir string, args ...string) (io.ReadCloser, error)
}
type ComposeCLI struct { bin string }
func NewComposeCLI() *ComposeCLI
func WithComposeRunner(r ComposeRunner) AppOption
```
- 路由：
  - `GET /api/compose` → `[]ComposeProject{name,managed,composeFile,containers:[{id,name,state,status,service}],runningCount}`
  - `POST /api/compose` body `{name,composeFile}` → `{name,composeFile}`
  - `POST /api/compose/{name}/{action}`（action ∈ up/down/stop/start/restart/build）→ `ComposeResult`；不可用 → 503 `COMPOSE_UNAVAILABLE`；非 managed → 400 `COMPOSE_NOT_MANAGED`
  - `GET /api/compose/{name}/logs?follow=1&tail=200`（WS）→ 仅 managed；server→client `{"type":"log","stream":"stdout","text":"..."}` / `{"type":"end"}` / `{"type":"error",...}`
  - `DELETE /api/compose/{name}?files=1` → `ComposeResult`

- [ ] **Step 1: 写失败测试**

`compose_test.go` 用 fake `ComposeRunner` 与 fake `DockerAPI`：
- `TestListComposeProjectsManagedAndDiscovered`：dataDir/compose/demo/docker-compose.yml 存在 + 容器 labels `com.docker.compose.project=demo`、`com.docker.compose.service=web`，另一项目 `ext` 仅由容器标签发现；断言列表含 demo（managed=true, composeFile="docker-compose.yml", runningCount 正确）与 ext（managed=false, composeFile=""），且尚未 up 的 managed 项目也列出。
- `TestSaveComposeProjectWritesFile`：POST 保存 `name=demo`、YAML 内容；断言文件写入 `dataDir/compose/demo/docker-compose.yml`（目录 0700、文件 0600）；非法名（含 `..`、大写、斜杠）、空内容、>1 MiB 内容返回 400 `BAD_REQUEST` 且不写文件。
- `TestComposeActionsArgsAndManagedCheck`：fake runner 记录 args；调用 up/down/stop/start/restart/build 断言 `args == ["-p","demo","-f","<file>","up","-d"]` 等（`file` 为真实路径）；断言 `Available` 被调用；非 managed 项目返回 400 `COMPOSE_NOT_MANAGED`；Available 返回错误 → 503 `COMPOSE_UNAVAILABLE`。
- `TestComposeLogsWS`：fake StreamLogs 返回带两行文本的 pipe；WS 客户端带 admin 头收取两条 `log` 与 `end`；非 managed → 400。
- `TestDeleteCompose`：files=1 时断言 runner 收到 down 且项目目录被删除；无 down 失败处理。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./server -run 'TestListCompose|TestSaveCompose|TestComposeActions|TestComposeLogs|TestDeleteCompose' -v`
Expected: FAIL。

- [ ] **Step 3: 实现**

`composecli.go`：`NewComposeCLI` 用 `exec.LookPath("docker")` 保存 bin（未找到也保留空串，由 Available 报错）；`Available(ctx)` 执行 `docker compose version`（5s 超时）失败返回错误；`Run(ctx, dir, args...)` 执行 `exec.CommandContext(ctx, bin, append([]string{"compose"}, args...)...)`，设置 `cmd.Dir=dir`、`cmd.SysProcAttr=&syscall.SysProcAttr{Setpgid:true}`、`cmd.Cancel` 杀 `-pid` 进程组、`cmd.WaitDelay=2*time.Second`；分别捕获 stdout/stderr 到 buffer，非零退出返回 `ComposeResult{ExitCode: exitCode, Stdout, Stderr}, nil`；启动失败返回 error（`Available` 缺失时调用方先判）。`StreamLogs` 执行同前缀 `args`，把 stdout/stderr 写到同一 `io.PipeWriter`（或合并 writer），返回 pipe reader 与取消函数（用 `io.ReadCloser` 包装，Close 时 cancel+Wait）；注意 `bin` 为空时返回 error。
`compose.go`：`projectNameRe = ^[a-z0-9][a-z0-9_-]{0,62}$`；`composeRoot(dataDir)=filepath.Join(dataDir,"compose")`；`projectDir(dataDir,name)` 并防御 `filepath.Clean` 后必须位于 composeRoot 内；`listComposeProjects` 扫描 composeRoot 子目录（仅合法名且存在 `docker-compose.yml`）并 `Get("/containers/json?all=1", &containers)` 聚合标签（安全处理 Docker 错误：若 Docker 查询失败，只返回 managed 项目与错误？设计：列表应尽量返回；实现上 Docker 错误时返回空容器信息但保留 managed 列表，如果错误是连接失败 handler 返回错误？按设计需要容器状态，所以 Docker 失败 → `dockerError` 映射 503；保持简单：失败直接返回错误）。
`save`：strict decode `{name,composeFile}`；校验名/非空/≤1 MiB（`http.MaxBytesReader`）；`os.MkdirAll(dir,0o700)` + 写临时文件 `0600` + rename 为 `docker-compose.yml`。
`action`：校验 name；检查 `composeFile` 存在（非 managed → 400 `COMPOSE_NOT_MANAGED`）；`Available` 失败 → 503 `COMPOSE_UNAVAILABLE`；构造 args（up 追加 `-d`）；`ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)`；调用 `Run(ctx, dir, args...)`；返回 200 `ComposeResult`（即使 exitCode != 0）；runner error（超时等）→ 502 `COMPOSE_FAILED`（Docker 错误映射不适用）。
`logs WS`：校验 managed 与 Available（失败返回 400/503 JSON，不升级）；解析 follow/tail；升级后 `StreamLogs(ctx, dir, "-p",name,"-f",file,"logs","--tail",strconv.Itoa(tail), ...follow "--follow" ..., "--no-color")`；逐行发送 `{"type":"log","stream":"stdout","text":...}`；结束发送 `end`，关闭 reader（defer）。
`delete`：校验 managed；`Available`；运行 `down`（args `-p name -f file down`），若 `files=1` 则 `os.RemoveAll(projectDir)`；返回 result。删除时可忽略 down 非零退出但仍删除？设计：files=1 时 `os.RemoveAll` 在 down 后执行，无论退出码（记录结果）；在 plan 中明确：files=1 且 down 失败（ExitCode!=0）也仍删目录？更安全仅 ExitCode==0 或强制？设计未定；为了简单，始终删目录（管理员明确请求），返回 down 结果。

- [ ] **Step 4: 运行确认通过**

Run: `gofmt -l server && go test ./server -v`
Expected: PASS。

- [ ] **Step 5: Commit（需用户允许）**

`git add server/composecli.go server/compose.go server/compose_test.go server/app.go && git commit -m "feat(server): Compose 项目管理与日志"`

---

### Task 10: Vue 3 前端（容器/镜像/Compose/网络/设置）

**Files:**
- Create: `frontend/package.json`、`frontend/package-lock.json`（npm install 生成）、`frontend/tsconfig.json`、`frontend/vite.config.ts`、`frontend/index.html`、`frontend/src/main.ts`、`frontend/src/App.vue`、`frontend/src/router.ts`、`frontend/src/api.ts`、`frontend/src/types.ts`、`frontend/src/theme.css`、`frontend/src/views/ContainersView.vue`、`frontend/src/views/ContainerDetailView.vue`、`frontend/src/views/ImagesView.vue`、`frontend/src/views/ComposeView.vue`、`frontend/src/views/NetworksView.vue`、`frontend/src/views/SettingsView.vue`
- Delete: `ui/index.html`、`ui/app.js`（由构建产物替代）
- Modify: `.gitignore`（增加 `frontend/node_modules/`、`ui/`）

**Interfaces:**
- Consumes: Task 5–9 的 `/api/*` REST/WS 与 JSON 字段；ffos 同源 API `/api/v1/auth/me`、`/api/v1/docker/settings`
- Produces: `npm run build` 生成 `ui/`（Vite `base: './'`、`build.outDir: '../ui'`、`emptyOutDir: true`）；`npm run type-check` 通过。

- [ ] **Step 1: 搭建前端工程并写 API/类型**

`frontend/package.json`：

```json
{
  "name": "ffos-docker-ui", "private": true, "version": "0.1.0", "type": "module",
  "scripts": { "dev": "vite", "build": "vite build", "type-check": "vue-tsc --noEmit" },
  "dependencies": { "vue": "^3.5.0", "vue-router": "^4.5.0", "@xterm/xterm": "^5.5.0", "@xterm/addon-fit": "^0.10.0" },
  "devDependencies": { "vite": "^5.4.0", "@vitejs/plugin-vue": "^5.1.0", "typescript": "~5.6.0", "vue-tsc": "^2.1.0" }
}
```

`vite.config.ts`：`defineConfig({ base: './', plugins: [vue()], build: { outDir: '../ui', emptyOutDir: true } })`。
`tsconfig.json`：Vue 3 + bundler 模式（`"types": ["vite/client"]`）。
`src/api.ts`：`api<T>(path, init?)` 用 `new URL('./api/' + path, document.baseURI)` 发 fetch（自动带 `Content-Type: application/json`，非 2xx 解析 `error.code/message` 抛 `ApiError`）；`wsURL(path)` 以同 URL 换 `ws:`/`wss:` 协议；`getPlatformSettings`/`patchPlatformSettings` 调 `/api/v1/docker/settings`（`credentials:'same-origin'`，PATCH 前 `GET /api/v1/auth/me` 取 `csrfToken` 加 `X-CSRF-Token`）。
`src/types.ts`：与 Task 5–9 响应 JSON 字段一致（`SystemInfo`、`ContainerSummary`、`ContainerDetail`、`ImageSummary`、`NetworkSummary`、`ComposeProject`、`ComposeResult`、`DockerSettings`、`DaemonStatus`）。

- [ ] **Step 2: 实现布局、路由与各页面**

`src/router.ts`：`createWebHashHistory()`；路由 `/containers`、`/containers/:id`、`/images`、`/compose`、`/networks`、`/settings`，默认重定向 `/containers`。
`src/App.vue`：侧边导航（容器/镜像/Compose/网络/设置）+ `<router-view>`；监听 `window.message`，`v === 1 && type === 'ffos:context'` 时按 `theme` 切换 `dark` class（`document.documentElement`），并响应式回退 `prefers-color-scheme`；向 `window.parent.postMessage({type:'ffos:window.setTitle', v:1, appId:'com.ffos.docker', title:'Docker 管理'}, '*')`（仅当 parent 存在）；所有样式在 `theme.css`（无外部字体/CDN）。
`ContainersView.vue`：加载 `api/containers?all=1`；表格展示 name/image/state/status/ports；每行按钮 start/stop/restart/remove（对应 POST/DELETE，操作成功刷新）；「新建容器」表单（image、name、ports 文本 `host:container[/proto]`、volumes 文本 `host:container[:ro]`、env 多行 `K=V`、restartPolicy、network、memory(MiB)->bytes、nanoCpus）调用 `POST api/containers`；state=exited 时显示启动等。
`ContainerDetailView.vue`：加载 `api/containers/:id`；显示详情/环境变量/挂载/网络；`日志` 通过 `wsURL('containers/'+id+'/logs?follow=1&tail=500')` 接收 `log` 消息追加到预格式化文本；`终端` 用 `@xterm/xterm` + `@xterm/addon-fit`：先 `POST api/containers/:id/exec {cmd:['/bin/sh'],tty:true}` 取 id，再连接 `wsURL('exec/'+execId)`，`term.onData(d => ws.send(JSON.stringify({type:'input',data:d})))`，收到 `output` 调 `term.write(m.data)`；`fit()` 后在 term resize/window resize 时发 `{type:'resize',cols,rows}`；收到 `exit` 或 unmount 关闭 WS、dispose term；`统计` 每 2s 轮询 `api/containers/:id/stats` 显示 CPU%/内存/网络/块 IO/PIDs，离开页面停止定时器。
`ImagesView.vue`：加载 `api/images`；pull 表单 -> `wsURL('images/pull?image='+encodeURIComponent(ref))`，显示 progress 消息与 done/error；删除按钮 `POST api/images/remove`；清理按钮 `POST api/images/prune {all:true}` 显示回收字节。
`ComposeView.vue`：加载 `api/compose`；项目卡片/列表展示 managed、runningCount、容器；新建/编辑表单（name、textarea YAML）保存 `POST api/compose`；按钮 up/down/stop/start/restart/build 调 `POST api/compose/:name/:action` 并展示 `exitCode/stdout/stderr`；`日志` 打开日志面板连接 `wsURL('compose/'+name+'/logs?follow=1&tail=500')`；删除按钮带确认调 `DELETE api/compose/:name?files=1`；非 managed 项目禁用动作并提示。
`NetworksView.vue`：加载 `api/networks`；创建（name、driver 选择 bridge/overlay/macvlan/ipvlan、subnet 可选）；删除带确认。
`SettingsView.vue`：加载 `api/system/info` 显示 Docker 版本/存储/驱动/data-root/镜像源；尝试 `getPlatformSettings()`，成功则显示表单（镜像源每行一个 URL 的 textarea、http-proxy/https-proxy/no-proxy 输入、data-root 输入、live-restore 复选框），保存调 `patchPlatformSettings()` 并显示结果/错误（daemon 重启提示「保存将重启 Docker，运行中的容器会重启」确认）；请求失败（404/网络错误）时降级：显示「当前平台未提供 Docker 设置 API，仅显示只读信息」并禁用表单。此视图在无 ffos 宿主（`ffos-app dev`）下也不阻塞其他页面。

`ui/` 目录：删除旧的 `ui/index.html`、`ui/app.js`，由 `npm run build` 生成。`.gitignore` 追加 `frontend/node_modules/` 与 `ui/`。

- [ ] **Step 3: 安装依赖与类型检查/构建**

Run: `cd frontend && npm install --no-audit --no-fund && npm run type-check && npm run build`
Expected: 无类型错误，生成 `../ui/index.html` 与 `../ui/assets/*`。

- [ ] **Step 4: 静态资源相对路径检查**

Run: `grep -nE 'src="/|href="/' ui/index.html || true`
Expected: 无 `/` 开头资源引用；资源引用为 `./assets/...`。

- [ ] **Step 5: Commit（需用户允许）**

`git add frontend .gitignore && git rm -r --cached ui 2>/dev/null || true; git add -u ui && git commit -m "feat(ui): 新增 Vue 3 Docker 管理前端"`

---

### Task 11: 打包、文档与端到端验证

**Files:**
- Modify: `Makefile`、`scripts/pack-app.sh`、`README.md`
- Modify: `docs/开发文档/概要设计.md`（如实现与设计有偏差时同步）、`docs/开发文档/详细设计/docker/README.md`（同步实现细节）
- 补全: `docs/开发文档/记忆/进度记忆.md`（按项目格式）

**Interfaces:**
- Consumes: Task 1–10 全部产物
- Produces: `make build`、`make test`、`make web-install`、`make web-test`、`make web-build`、`make pack`（生成 `dist/com.ffos.docker.opkg`）；README 与文档同步。

- [ ] **Step 1: 更新 Makefile 与打包脚本**

`Makefile` 目标：

```make
APP_ID := com.ffos.docker

.PHONY: build test web-install web-build web-test pack clean

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -o bin/server ./server

test:
	CGO_ENABLED=0 go test ./...

web-install:
	cd frontend && npm ci

web-build:
	cd frontend && npm run build

web-test:
	cd frontend && npm run type-check

pack: web-build build
	mkdir -p dist
	./scripts/pack-app.sh . dist/$(APP_ID).opkg

clean:
	rm -rf bin dist ui frontend/node_modules
```

`scripts/pack-app.sh` 的 `tar` 参数追加 `--exclude='frontend/node_modules' --exclude='node_modules'` 防止依赖目录打入包；保留现有排除项和占位检查。

`README.md` 更新为 ffos Docker 管理应用说明：功能范围、前置条件（Docker Engine、docker compose v2 CLI、宿主机 `docker` 组、Go 1.22+、Node ≥18 仅构建需要）、构建/测试/打包命令、本地开发 `ffos-app dev`、安装授权 `app-key.json` 需平台方签发（不提交私钥）、设置 API 依赖 ffos 平台、链接到 `docs/开发文档/详细设计/docker/README.md`。

- [ ] **Step 2: 运行两仓检查**

Run: (ffos 主仓)
```bash
cd ../ffos
gofmt -l internal/apps internal/httpapi internal/dockerdaemon
go test ./internal/apps/... ./internal/httpapi/... ./internal/dockerdaemon/...
go vet ./...
```
Expected: gofmt 无输出；所有测试 PASS；vet 通过。

Run: (本仓)
```bash
gofmt -l server
python3 tools/doc_kit/doc_lint.py
python3 tools/doc_kit/doc_symbols.py
make test
make web-test
make pack
```
Expected: 全部通过（文档 0 error；符号 16 PASS 或随文档更新通过；Go 测试 PASS；前端类型检查通过；生成 `dist/com.ffos.docker.opkg`）。

- [ ] **Step 3: 检查打包内容与本地冒烟**

```bash
tar -tzf dist/com.ffos.docker.opkg | head -40
tar -tzf dist/com.ffos.docker.opkg | grep -E 'node_modules|\.ffos-dev' && exit 1 || true
```
Expected: 包根含 `manifest.json`、`icon.svg`、`bin/server`、`ui/index.html`、`ui/assets/*`；不含 `node_modules`、`.ffos-dev`、占位脚本。

本地开发冒烟（Docker 可达、当前用户可访问 docker.sock）：
```bash
# 若 ffos-app 不存在先在 ffos 主仓构建: make -C ../ffos ffos-app
../ffos/build/ffos-app dev . --listen 127.0.0.1:18090 --no-browser &
curl -sS http://127.0.0.1:18090/apps/com.ffos.docker/api/system/info
docker ps --format '{{.Names}}' | head -3
```
Expected: `system/info` 返回 JSON（含 Docker 版本）；（在浏览器中）打开 `http://127.0.0.1:18090/apps/com.ffos.docker/` 能加载页面，容器/镜像/网络列表与 `docker ps/images/network ls` 一致；能启停一个测试容器并查看日志/终端（如有本机可测试容器）。

- [ ] **Step 4: 记录进度记忆与收尾**

按 `AGENTS.md` 在 `docs/开发文档/记忆/进度记忆.md` 追加已执行条目（双仓改动、命令结果、未做项），更新 `任务列表/index.md` 中 TASK-001 状态/计划路径；若最终需提交，等用户明确允许。

- [ ] **Step 5: Commit（需用户允许）**

两仓分别 `git add` 并提交（不自动提交；用户允许后执行）。
