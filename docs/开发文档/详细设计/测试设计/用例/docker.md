# docker 模块测试用例

| 属性 | 值 |
| --- | --- |
| 模块 | docker |
| 关联设计 | 详细设计/docker/README.md |
| 更新日期 | 2026-12-23 |

## 用例清单

| 编号 | 关联需求 | 前置条件 | 步骤 | 预期 | 自动化 |
| --- | --- | --- | --- | --- | --- |
| TC-DOCKER-001 | REQ-001 | ffos 主仓代码 | 解析 `schemaVersion: 1` 合法 manifest | 通过；`permissions` 为空 | `internal/apps/manifest_test.go`（待实现） |
| TC-DOCKER-002 | REQ-001 | ffos 主仓代码 | 解析 `schemaVersion: 1` 且带 `permissions: ["docker"]` | 返回 `ErrInvalid` | `internal/apps/manifest_test.go`（待实现） |
| TC-DOCKER-003 | REQ-001 | ffos 主仓代码 | 解析 `schemaVersion: 2` 带 `permissions: ["docker"]` 的服务应用 | 通过 | `internal/apps/manifest_test.go`（待实现） |
| TC-DOCKER-004 | REQ-001 | ffos 主仓代码 | v2 带未知权限、重复权限、静态应用带权限 | 均返回 `ErrInvalid` | `internal/apps/manifest_test.go`（待实现） |
| TC-DOCKER-005 | REQ-001 | ffos 主仓代码 | 为含 `docker` 权限的应用渲染 systemd 单元 | 含 `SupplementaryGroups=docker` 与 `After=... docker.service` | `internal/apps/manager_test.go`（待实现） |
| TC-DOCKER-006 | REQ-001 | ffos 主仓代码 | 为无权限应用渲染 systemd 单元 | 输出与改动前一致 | `internal/apps/manager_test.go`（待实现） |
| TC-DOCKER-007 | REQ-001 | ffos 主仓代码 + 假权限检查 | 缺 docker 组或 socket 时安装含 docker 权限的应用 | 返回 `APP_DOCKER_UNAVAILABLE`，不创建目录/用户/单元 | `internal/apps/*_test.go`（待实现） |
| TC-DOCKER-008 | REQ-001 | ffos 主仓 API 测试环境 | 普通用户/未登录访问 `GET /api/v1/docker/settings` | 403/401 | `internal/httpapi/*_test.go`（待实现） |
| TC-DOCKER-009 | REQ-001 | ffos 主仓 API 测试环境 | 管理员 `PATCH /api/v1/docker/settings` 缺 CSRF | 403 `CSRF_INVALID` | `internal/httpapi/*_test.go`（待实现） |
| TC-DOCKER-010 | REQ-001 | ffos 主仓 API 测试环境 | `PATCH` 非法镜像源/代理/dataRoot/liveRestore | 400 `DOCKER_SETTINGS_INVALID`，文件不变 | `internal/httpapi/*_test.go`（待实现） |
| TC-DOCKER-011 | REQ-001 | ffos 主仓 API 测试环境 | `PATCH` 合法字段且 daemon.json 含未知键 | 白名单键更新、未知键保留、写 `.bak`、调用 restart、写审计 | `internal/dockerdaemon/*_test.go`（待实现） |
| TC-DOCKER-012 | REQ-001 | ffos 主仓 API 测试环境 | restart 失败 | 恢复旧 daemon.json，返回 500 `DOCKER_RESTART_FAILED` | `internal/dockerdaemon/*_test.go`（待实现） |
| TC-DOCKER-013 | REQ-001 | 应用后端测试 | 无身份头/普通用户头调用任意 `/api/*` | 401/403 | `server/*_test.go`（待实现） |
| TC-DOCKER-014 | REQ-001 | 应用后端 + 假 Docker API | 容器列表/详情/启停/重启/删除 | 调用对应 Docker 路径并返回归一化结果；不存在返回 404 | `server/*_test.go`（待实现） |
| TC-DOCKER-015 | REQ-001 | 应用后端 + 假 Docker API | 创建容器参数校验与映射（端口/卷/重启策略） | 合法请求映射到 `/containers/create`；非法名/镜像返回 400 | `server/*_test.go`（待实现） |
| TC-DOCKER-016 | REQ-001 | 应用后端 + 假 Docker API | WebSocket 日志（普通流与 TTY 流） | 输出 JSON line 消息，stderr 分流正确，结束发 `end` | `server/*_test.go`（待实现） |
| TC-DOCKER-017 | REQ-001 | 应用后端 + 假 Docker API | 创建 exec 并附加 WS，发送 input/resize/close | Docker 收到 input/resize 请求，客户端收到 output/exit | `server/*_test.go`（待实现） |
| TC-DOCKER-018 | REQ-001 | 应用后端 + 假 Docker API | 镜像拉取进度流、删除、清理 | 进度消息完整，完成发 `done`，删除/清理路径正确 | `server/*_test.go`（待实现） |
| TC-DOCKER-019 | REQ-001 | 应用后端 + 假 Compose runner | 创建 compose 项目并执行 up/down/logs | 文件写入 `FFOS_APP_DATA_DIR/compose/<name>/`；argv 为固定 `docker compose ...`；缺 CLI 返回 503 | `server/*_test.go`（待实现） |
| TC-DOCKER-020 | REQ-001 | 应用后端 + 假 Docker API | 网络列表/创建/删除 | 对应 Docker 接口调用与错误映射正确 | `server/*_test.go`（待实现） |
| TC-DOCKER-021 | REQ-001 | 本机 Docker + 构建产物 | 安装/运行应用并访问 `/apps/<id>/`（或 `ffos-app dev`） | 页面加载、容器/镜像/网络/Compose 列表与操作可用 | 手工冒烟 |
| TC-DOCKER-022 | REQ-001 | Node ≥ 18 与 Go | 执行 `make test`、`npm run build`、`make pack` | 全部通过，`.opkg` 包根含 manifest/icon/ui/bin | 命令 |
| TC-DOCKER-023 | REQ-001 | ffos 主仓 API 测试环境 | daemon.json 不存在 / 内容非法时分别 GET；PATCH 提交与现值相同的字段 | 缺失→200 默认值；非法→500 `DOCKER_SETTINGS_READ_FAILED`；无变化 PATCH 不写文件不重启不审计 | `internal/dockerdaemon/*_test.go`（待实现） |
| TC-DOCKER-024 | REQ-001 | 应用后端 + 假 Docker API | 创建仅标签存在的 Compose 项目（无管理文件）并尝试 up/logs/delete | `GET /api/compose` 返回 `managed:false, composeFile:""`；动作/日志/删除返回 400 `COMPOSE_NOT_MANAGED` | `server/*_test.go`（待实现） |
| TC-DOCKER-025 | REQ-001 | ffos 主仓 API 测试环境 | PATCH `registryMirrors: []`、`proxies` 全空、`liveRestore:false` | 对应键被删除或显式写入 false；未知键保留 | `internal/dockerdaemon/*_test.go`（待实现） |

## 维护规则

- 每个模块一份，TC 编号在本文件内递增；跨模块用例放主模块并注明。
- 关联需求写 `REQ-xxx`；纯重构 / 杂务写 `—`。
- 「自动化」写具体测试文件与用例名，便于在用例执行记录里回填结果。
