# docker 模块测试用例

| 属性 | 值 |
| --- | --- |
| 模块 | docker |
| 关联设计 | 详细设计/docker/README.md |
| 更新日期 | 2026-12-23 |

## 用例清单

| 编号 | 关联需求 | 前置条件 | 步骤 | 预期 | 自动化 | 状态 |
| --- | --- | --- | --- | --- | --- | --- |
| TC-DOCKER-001 | REQ-001 | ffos 主仓代码 | 解析 `schemaVersion: 1` 合法 manifest | 通过；`permissions` 为空 | `internal/apps` `TestParseValidManifests` | 通过 |
| TC-DOCKER-002 | REQ-001 | ffos 主仓代码 | 解析/校验 `schemaVersion: 1` 且带 `permissions: ["docker"]` | 返回 `ErrInvalid` | `internal/apps` `TestValidateManifestRejectsInvalid`（v1 permissions 子例） | 通过 |
| TC-DOCKER-003 | REQ-001 | ffos 主仓代码 | 解析 `schemaVersion: 2` 带 `permissions: ["docker"]` 的服务应用 | 通过并保留权限 | `internal/apps` `TestParseManifestV2Permissions` | 通过 |
| TC-DOCKER-004 | REQ-001 | ffos 主仓代码 | v2 带未知权限、重复权限、静态应用带权限 | 均返回 `ErrInvalid` | `internal/apps` `TestValidateManifestRejectsInvalid`（v2 子例） | 通过 |
| TC-DOCKER-005 | REQ-001 | ffos 主仓代码 | 为含 `docker` 权限的应用渲染 systemd 单元 | 含 `SupplementaryGroups=docker` 与 `After=network.target docker.service` | `internal/apps` `TestRenderUnitDockerPermission`、`TestInstallDockerPermissionSuccess` | 通过 |
| TC-DOCKER-006 | REQ-001 | ffos 主仓代码 | 为无权限应用渲染 systemd 单元 | 输出与改动前一致、不含 docker 指令 | `internal/apps` `TestRenderUnitDockerPermission`（无权限分支）、`TestRenderUnitEscapesSystemdArgs` | 通过 |
| TC-DOCKER-007 | REQ-001 | ffos 主仓代码 + 假权限检查 | 缺 docker 组或 socket 时安装含 docker 权限的应用 | 返回 `ErrDockerUnavailable`（HTTP 409 `APP_DOCKER_UNAVAILABLE`），不创建目录/用户/单元 | `internal/apps` `TestInstallDockerPermissionPrereqFailure`；HTTP 映射见 `internal/httpapi` 应用安装测试 | 通过 |
| TC-DOCKER-008 | REQ-001 | ffos 主仓 API 测试环境 | 普通用户/未登录访问 `GET/PATCH /api/v1/docker/settings` | 401/403 且不触碰文件与 systemctl | `internal/httpapi` `TestDockerSettingsRequiresAdmin` | 通过 |
| TC-DOCKER-009 | REQ-001 | ffos 主仓 API 测试环境 | 管理员 `PATCH /api/v1/docker/settings` 缺/错 CSRF | 403 `CSRF_INVALID` | `internal/httpapi` `TestDockerSettingsPatchRequiresCSRFAndValidates` | 通过 |
| TC-DOCKER-010 | REQ-001 | ffos 主仓 API 测试环境 | `PATCH` 非法 JSON/未知字段/非法镜像源/代理/dataRoot/liveRestore | 400 `DOCKER_SETTINGS_INVALID`，文件不变、不调用 systemctl | `internal/httpapi` `TestDockerSettingsPatchRequiresCSRFAndValidates`；`internal/dockerdaemon` `TestPatchValidation` | 通过 |
| TC-DOCKER-011 | REQ-001 | ffos 主仓 API 测试环境 | `PATCH` 合法字段且 daemon.json 含未知键 | 白名单键更新、未知键保留、写 `.bak`、调用 restart、写审计（detail 仅键名） | `internal/httpapi` `TestDockerSettingsPatchSuccessAndAudit`；`internal/dockerdaemon` `TestPatchUpdatesWhitelistAndPreservesUnknown` | 通过 |
| TC-DOCKER-012 | REQ-001 | ffos 主仓 API 测试环境 | restart 失败 | 恢复旧 daemon.json，随后 `systemctl start docker` 恢复服务；`Store.Patch` 内部错误区分恢复成功/失败，HTTP 统一返回 500 `DOCKER_RESTART_FAILED`（消息 `failed to restart docker`） | `internal/dockerdaemon` `TestPatchRestartFailureRollsBack`、`TestPatchRestartFailureStartFails`、`TestPatchRestartFailureAfterEmptyConfig`；`internal/httpapi` `TestDockerSettingsPatchRestartFailure` | 通过 |
| TC-DOCKER-013 | REQ-001 | 应用后端测试 | 无身份头/普通用户头调用 `/api/*` | 401 `AUTH_REQUIRED` / 403 `FORBIDDEN`，不调用 Docker | `server` `TestRequireAdmin`、`TestContainerRoutesRequireAdmin`（其余路由共用同一中间件） | 通过 |
| TC-DOCKER-014 | REQ-001 | 应用后端 + 假 Docker API | 容器列表/详情/启停/重启/删除 | 调用对应 Docker 路径并返回归一化结果；不存在返回 404 | `server` `TestListContainersMapping`、`TestInspectContainerMapping`、`TestContainerActionsAndRemove` | 通过 |
| TC-DOCKER-015 | REQ-001 | 应用后端 + 假 Docker API | 创建容器参数校验与映射（端口/卷/重启策略/命令/入口点） | 合法请求映射到 `/containers/create`；非法名/镜像返回 400 | `server` `TestCreateContainerValidationAndMapping` | 通过 |
| TC-DOCKER-016 | REQ-001 | 应用后端 + 假 Docker API | WebSocket 日志（普通流与 TTY 流）、同源 Origin 校验 | 输出 JSON line 消息，stderr 分流正确，结束发 `end`；跨 Host Origin 拒绝（403），缺失 Origin 放行 | `server` `TestLogsWSStreamsLines`、`TestLogsTTYRawStream`、`TestLogsWSExitsProperlyOnDaemonError`、`TestLogLineTruncation`、`TestLogsQueryValidationAndStdoutZero`、`TestWebSocketOriginCheck` | 通过 |
| TC-DOCKER-017 | REQ-001 | 应用后端 + 假 Docker API | 创建 exec 并附加 WS，发送 input/resize/close；客户端断开 | Docker 收到 input/resize 请求，客户端收到 output/exit；断开时关闭 exec 流解除写阻塞并清理会话 | `server` `TestExecRegistryTTLAndOwner`、`TestExecCreateValidation`、`TestExecWSBidirectional`、`TestExecWSStreamEOFSendsExit`、`TestExecWSRejectsUnknownOrForeignSession`、`TestExecWSClientDisconnectClosesStream` | 通过 |
| TC-DOCKER-018 | REQ-001 | 应用后端 + 假 Docker API | 镜像拉取进度流、删除、清理 | 进度消息完整，完成发 `done`，删除/清理路径正确；前端提供「清理悬空镜像」（`all:false`）与「清理所有未使用镜像」（`all:true`）两个确认入口 | `server` `TestListImages`、`TestImagePullWSUsesDockerCreateAndStreamsProgress`、`TestImagePullWSInvalidRef`、`TestImageRemoveAndPrune`；本机真实拉取/删除见 TC-DOCKER-021 | 通过 |
| TC-DOCKER-019 | REQ-001 | 应用后端 + 假 Compose runner | 创建 compose 项目并执行 up/down/logs | 文件写入 `FFOS_APP_DATA_DIR/compose/<name>/`（0700/0600）；argv 为固定 `docker compose ...`；缺 CLI 返回 503 | `server` `TestSaveComposeProjectWritesFile`、`TestComposeActionsArgsAndManagedCheck`、`TestComposeLogsWS`、`TestComposeCLIRunAndStreamLogs`、`TestDeleteCompose` | 通过 |
| TC-DOCKER-020 | REQ-001 | 应用后端 + 假 Docker API | 网络列表/创建/删除 | 对应 Docker 接口调用正确（创建走 `POST /networks/create`，删除走 `DELETE /networks/{id}`）与错误映射正确 | `server` `TestListNetworks`、`TestCreateNetworkValidationAndMapping`、`TestDeleteNetwork` | 通过 |
| TC-DOCKER-021 | REQ-001 | 本机 Docker + 构建产物 | `ffos-app dev` 下经网关访问 `/apps/<id>/`，真实调用容器/镜像/网络/Compose API 与 WS，并在生产 sandbox iframe 中操作页面 | 页面加载；Compose 创建/up/日志 WS/down/删除；镜像 pull/remove；网络创建/删除；容器日志 WS；exec input/resize/exit；自定义确认弹窗在 sandbox 中可用 | 手工冒烟（命令与输出见 `测试记录/用例执行记录.md`、`测试报告.md`）；未在真实 ffos 系统安装 `.opkg` | 部分通过（sandbox 浏览器 + 本机 Docker/WS 通过；真机 ffos 安装待环境） |
| TC-DOCKER-022 | REQ-001 | Node ≥ 18 与 Go | 执行 `make test`、`go test -race`、`make web-test`、`make web-build`、`make pack` | 全部通过，`.opkg` 包根含 manifest/icon/ui/bin | 命令执行（`gofmt`/`go vet`/`make test`/`go test -race`/`make web-test`/`make web-build`/`make pack`/`bash -n scripts/pack-app.sh`） | 通过 |
| TC-DOCKER-023 | REQ-001 | ffos 主仓 API 测试环境 | daemon.json 不存在 / 内容非法时分别 GET；PATCH 提交与现值相同的字段 | 缺失→200 默认值；非法→500 `DOCKER_SETTINGS_READ_FAILED`；无变化 PATCH 不写文件不重启不审计 | `internal/httpapi` `TestDockerSettingsGetDefaultsAndActive`、`TestDockerSettingsPatchNoChange`；`internal/dockerdaemon` `TestGetMissingFileDefaults`、`TestGetInvalidJSONReturnsReadFailed`、`TestPatchInvalidExistingJSONReturnsReadFailed`、`TestPatchNoChangeSkipsRestart` | 通过 |
| TC-DOCKER-024 | REQ-001 | 应用后端 + 假 Docker API | 创建仅标签存在的 Compose 项目（无管理文件）并尝试 up/logs/delete | `GET /api/compose` 返回 `managed:false, composeFile:""`；动作/日志/删除返回 400 `COMPOSE_NOT_MANAGED` | `server` `TestListComposeProjectsManagedAndDiscovered`、`TestComposeActionsArgsAndManagedCheck`、`TestComposeLogsWS`、`TestDeleteCompose` | 通过 |
| TC-DOCKER-025 | REQ-001 | ffos 主仓 API 测试环境 | PATCH `registryMirrors: []`、`proxies` 全空、`liveRestore:false` | 对应键被删除或显式写入 false；未知键保留 | `internal/dockerdaemon` `TestPatchEmptyDeletesKeys`、`TestPatchDuplicateProxiesReplaced` | 通过 |
| TC-DOCKER-026 | REQ-001 | 应用后端配置 `FFOS_APP_SOCKET` | 调用 `config.listen()` 创建 Unix socket | socket 权限为 `0600`（仅属主可连接） | `server` `TestConfigListenUnixSocket` | 通过 |
| TC-DOCKER-027 | REQ-001 | 应用后端数据目录 + 符号链接项目目录 | 列表/动作/保存访问指向外部目录的符号链接项目 | 扫描忽略；动作返回 400 `COMPOSE_NOT_MANAGED`；保存拒绝且外部文件不变 | `server` `TestComposeRejectsSymlinkProjectDirectory` | 通过 |
| TC-DOCKER-028 | REQ-001 | ffos 主仓 `dockerdaemon` | 并发提交 `registryMirrors` 与 `liveRestore` 两个 PATCH | 互斥锁串行化，最终文件同时保留两项、restart 调用两次 | `internal/dockerdaemon` `TestPatchConcurrentNoLostUpdate`（`go test -race` 通过） | 通过 |
| TC-DOCKER-029 | REQ-001 | 前端源码与构建产物 | grep 检查原生对话框调用；运行确认弹窗逻辑测试；在 sandbox iframe 中执行删除确认/取消/ESC/遮罩流程 | `frontend/src` 无原生 confirm/alert/prompt；逻辑测试通过；sandbox 下原生 confirm 返回 false，自定义弹窗支持取消/ESC/遮罩/确认删除并自动聚焦 | `frontend/scripts/confirm-test.mjs`；Firefox headless + geckodriver 临时 harness（`测试报告.md` 记录） | 通过 |
| TC-DOCKER-030 | REQ-001 | 容器详情日志 WS 关闭/错误 | 关闭或异常断开日志 WS 后再次点击开始日志 | `logActive` 复位，按钮恢复「开始日志」可重连 | 无自动化 UI 测试；`vue-tsc` 类型检查 + 代码审查 | 部分通过（未做浏览器重连点击测试） |
| TC-DOCKER-031 | REQ-001 | 应用构建产物 | `make pack` 后检查 `.opkg` 内容 | 仅含运行时白名单 `manifest.json`、`icon.svg`、`bin/server`、`ui/index.html`、`ui/assets/*`（存在时含 `app-key.json`）；不含 `frontend`、`server`、`docs`、`tools`、`scripts`、`.claude`、`.doc-kit`、`.superpowers`、`fnos.host`、`node_modules`、`dist`、`*.opkg` 等 | 命令 `tar -tzf` 内容检查 | 通过 |
| TC-DOCKER-032 | REQ-001 | 本机 Docker | 通过 API 创建唯一测试网络后删除 | 返回 201 与 id；Docker 中可见；DELETE 204 后 Docker/列表均不存在 | 手工冒烟（真实 `POST /networks/create` 修复后验证） | 通过 |
| TC-DOCKER-033 | REQ-001 | 应用后端 + 可访问 Docker Hub 的网络/代理 | 无关键词加载默认热门列表；关键词搜索公开镜像仓库、查看仓库标签、验证非法参数与上游错误映射；本机调用 search/tags | 无关键词请求上游 `query=*`（不追加 `ordering=-pull_count`，沿用 Docker Hub 默认推荐排序）并返回归一化 `total/page/pageSize/results`；关键词与标签接口参数校验/管理员鉴权/错误映射正确；官方仓库按 `library/<name>` 查询标签；真实 Hub 返回仓库与标签 | `server` `TestRegistrySearchHandler`、`TestRegistryTagsHandler`、`TestHubRegistryClientRequestsAndMapping`、`TestHubRegistryClientErrors`、`TestDaemonJSONProxyFunc`、`TestRegistryValidationHelpers`；本机 Hub API 冒烟 | 通过 |
| TC-DOCKER-034 | REQ-001 | 应用后端 + 可访问 Docker Hub 的网络/代理 | 请求 `/api/registry/logo` 获取官方仓库与社区仓库图标；验证非法参数、管理员鉴权、无图标/SVG/非法域名/缓存与上游错误 | 返回图片二进制与 `Content-Type`、`nosniff`、缓存头；非法参数 400、非管理员 401/403、无图标/类型非法 404、网络错误 503、其余 502；官方页 `/_/<name>`、社区页 `/r/<ns>/<name>`；仅白名单域名；成功/负缓存生效 | `server` `TestRegistryLogoHandler`、`TestHubRegistryClientFetchLogo`；本机 Hub 图标冒烟（nginx/grafana 返回 PNG） | 通过 |

| TC-DOCKER-035 | REQ-001 | 应用后端 + 本地镜像页 + 本机 Docker | 在本地镜像页点击「运行」打开弹窗，填写容器名、重启策略、网络、CPU/内存、端口映射、存储映射、环境变量、高权限、能力增删与启动命令并提交；覆盖空白行忽略、非法输入校验、多标签与悬空镜像 ID 选择；勾选创建后立即启动并验证启动失败提示 | 弹窗字段与默认值正确（创建后立即启动默认勾选）；非法输入显示中文错误且不调用创建；合法请求映射到 `POST /api/containers`（含 `privileged`/`capAdd`/`capDrop`）；创建后 `POST /api/containers/{id}/start` 返回 204，页面提示成功；Docker inspect 字段与表单一致；启动失败时保留容器并显示错误 | `server` `TestCreateContainerValidationAndMapping`；`frontend/scripts/container-form-test.mjs`；`ffos-app dev` 下 Firefox headless 浏览器冒烟（`测试报告.md`） | 通过 |

| TC-DOCKER-036 | REQ-001 | 应用后端 + 本地镜像页 + 本机 Docker | 打开本地镜像「运行」弹窗自动读取镜像默认暴露端口；验证 `GET /api/images/inspect` 返回排序/过滤后的 `exposedPorts`、空数组、非法参数 400 与未授权 401；确认弹窗预填端口映射行（本地端口默认等于容器端口）、可修改/删除，并在无暴露端口时提示手动添加；修改预填本地端口后创建并启动容器 | 后端返回 `{id,repoTags,exposedPorts}` 且端口按数值/协议排序、非法键过滤、空为 `[]`、非法 id 400 不调用 Docker、未授权 401；`nginx:alpine` 弹窗自动出现 `80/tcp` 端口行并提示来源；修改本地端口后提交成功且 Docker inspect 端口绑定一致 | `server` `TestInspectImageDefaults`；`frontend/scripts/container-form-test.mjs`（`defaultPortRows`）；浏览器冒烟（`测试报告.md`） | 通过 |

| TC-DOCKER-037 | REQ-002 | 前端纯逻辑 + sandbox iframe 浏览器 | 运行中容器含 TCP 公开端口时显示「打开链接」；单端口直接打开，多端口下拉选择；非运行/无 TCP/非法端口不显示；在 sandbox iframe 中通过 Host Bridge `ffos:open` 发送 URL，独立页回退 `window.open`；校验非法协议/主机/端口 | 单端口显示按钮、多端口显示 `publicPort → privatePort/tcp` 下拉项；Host Bridge 收到 `{type:'ffos:open',v:1,appId:'com.ffos.docker',url:'http(s)://<当前hostname>:<publicPort>'}`；非运行/非法端口无入口；非法 URL 被拒绝且不发送消息 | `frontend/scripts/container-actions-test.mjs`；浏览器冒烟（`测试报告.md`） | 通过 |
| TC-DOCKER-038 | REQ-002 | 前端 + 本机 Docker | 运行中容器点击 Shell 进入详情自动打开 exec 终端；点击日志进入详情自动开始日志流；停止容器后检查入口变化；回归现有启停重启删除与详情按钮 | Shell 进入 `?panel=terminal` 并出现 xterm、状态“已连接”；日志进入 `?panel=logs`、状态“日志流已连接”；停止容器后无 Shell/打开链接且日志入口仍在；既有操作正常 | 浏览器冒烟（`测试报告.md`）；现有后端 exec/日志测试 | 通过 |

## 维护规则

- 每个模块一份，TC 编号在本文件内递增；跨模块用例放主模块并注明。
- 关联需求写 `REQ-xxx`；纯重构 / 杂务写 `—`。
- 「自动化」写具体测试文件与用例名，便于在用例执行记录里回填结果。
- 「状态」区分 通过 / 部分通过 / 未自动化；未自动化或受环境限制的用例必须如实说明。
