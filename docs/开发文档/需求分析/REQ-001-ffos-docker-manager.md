# REQ-001：ffos Docker 管理应用

| 属性 | 值 |
| --- | --- |
| 需求编号 | REQ-001 |
| 状态 | 已完成（待真机验收） |
| 涉及模块 | 详细设计/docker/README.md；ffos 主仓 internal/apps、internal/httpapi、internal/dockerdaemon |
| 关联任务 | TASK-001 |

## 背景

ffos 第一版（Ubuntu 22.04/24.04 Web 管理桌面）明确不内置 Docker/容器管理；ffos 应用以专用非特权用户运行，无法访问 `/var/run/docker.sock`。管理员需要在 ffos 桌面里管理本机 Docker（容器、镜像、Compose 项目、网络与 Docker 设置），能力覆盖参考飞牛 fnOS 的 Docker 应用，但架构必须按 ffos 的独立应用契约实现，而不是照搬飞牛。

## 目标

- 交付 ffos 独立服务应用 `ffos_docker`：Vue 3 + TypeScript + Vite 前端与 Go 后端，打包为 `.opkg`，安装后在 ffos 桌面 iframe 窗口使用。
- ffos 主仓支持受信应用通过 manifest 声明 `docker` 权限：安装前校验 docker 组与 socket，生成 systemd 单元时附加 `SupplementaryGroups=docker`。
- Docker daemon 级设置（镜像加速源/代理/data-root/live-restore）由 ffos 主仓新增的管理员 API 以 root 执行，应用设置页调用。
- 提供 Docker Hub 公开镜像仓库搜索与标签查看，选择标签后复用镜像拉取流程。
- 应用后端接口仅管理员（`X-Ffos-Role=admin`）可调用。

## 范围

- 包含：容器管理（列表/详情/创建/启停重启/删除/日志流/终端/统计）、镜像管理（列表/拉取进度流/运行/删除/清理）、镜像仓库（Docker Hub 公开仓库搜索/分页/标签列表/选择标签拉取）、Compose 项目管理（创建项目文件/启停/日志/删除）、网络管理（列表/创建/删除）、Docker 系统设置（经 ffos API）、ffos manifest 权限扩展与 systemd docker 组、管理员鉴权与审计。
- 不包含：多主机/远程 Docker、Swarm/Kubernetes、普通用户只读访问、私有镜像仓库认证、自定义镜像仓库源管理、修改已有容器配置（重建）、ffos 非特权应用通用模型的改造。

## 验收标准

| 编号 | 验收项 | 判定方式 |
| --- | --- | --- |
| AC-1 | ffos 主仓支持 manifest 权限声明（`docker`）：含该权限的服务应用 systemd 单元带 `SupplementaryGroups=docker`；缺少 docker 组/ socket 时安装失败并给出明确错误；无权限应用不受影响 | `go test ./internal/apps/...` + 安装/卸载集成测试 |
| AC-2 | 应用以 `.opkg` 安装运行在 ffos，经 `/apps/<id>/` 网关访问；管理员可用全部接口，非管理员返回 401/403 | 后端测试 + 网关集成验证 |
| AC-3 | 容器可列表/查看详情/创建/启动/停止/重启/删除；日志可流式查看；可打开 exec 终端并 resize；容器资源统计可查询 | 后端测试 + 本机 Docker 冒烟 |
| AC-4 | 镜像可列表/拉取（带进度流）/删除/清理 | 后端测试 + 本机 Docker 冒烟 |
| AC-5 | Compose 项目可创建（保存 compose 文件）、列出、启动/停止/重启/日志/删除 | 后端测试 + 本机 Docker 冒烟 |
| AC-6 | 网络可列表/创建/删除 | 后端测试 + 本机 Docker 冒烟 |
| AC-7 | ffos 新增管理员 Docker 设置 API（`GET/PATCH /api/v1/docker/settings`）：白名单校验 daemon.json、原子写入、重启 docker.service、CSRF 校验与审计；应用设置页可读写，ffos 不可用时降级只读 | `go test ./internal/httpapi/... ./internal/dockerdaemon/...` + 手工验证 |
| AC-8 | 前端 `npm run build`、后端 `go test ./...`、`make pack` 通过；文档自检 0 error | 命令执行记录 |
| AC-9 | 镜像仓库页可搜索 Docker Hub 公开仓库，无关键词时默认沿用 Docker Hub 推荐排序展示热门镜像（与飞牛一致，不按下载量强制排序）；可查看标签并选择标签拉取；仓库卡片展示从仓库获取的图标（失败回退首字母）；后端归一化搜索结果/标签、校验参数与管理员身份，并处理上游 404/429/5xx 与网络超时错误 | `go test ./server/...` + 本机 Docker Hub API 冒烟 |
| AC-10 | 本地镜像页每行提供「运行」，打开应用内配置弹窗（容器名、重启策略、网络、CPU/内存限制、端口映射、存储映射与读写权限、环境变量、高权限、能力增删、启动命令、创建后立即启动）；打开弹窗自动读取镜像声明的默认暴露端口并预填可编辑/删除的端口映射（本地端口默认等于容器端口，按端口/协议排序，无暴露端口时提示手动添加）；支持多标签切换、悬空镜像按镜像 ID 运行与空白动态行忽略；后端新增 `/api/images/inspect` 与创建接口 `privileged`/`capAdd`/`capDrop` 校验映射；启动失败时保留已创建容器并提示；不包含 GPU 设备映射、link 与多网络接入 | `go test ./server/...` + `make web-test` + `make web-build` + 本机浏览器/Docker 冒烟 |

### 验收说明与残留风险

- AC-1、AC-3、AC-4、AC-5、AC-6、AC-8 已通过自动化测试、本机 Docker/WebSocket 冒烟与生产 sandbox 浏览器验证。
- AC-9 已通过后端单元测试与本机真实 Docker Hub API 冒烟（搜索与标签查询；依赖宿主机网络或代理配置）。
- AC-10 已通过后端映射/校验与镜像 inspect 测试、前端类型检查/构建/表单逻辑测试，以及 `ffos-app dev` 网关下真实浏览器操作弹窗创建并启动 `nginx:alpine` 的冒烟（弹窗自动预填镜像默认 `80/tcp` 端口行，修改本地端口后提交；Docker inspect 验证 privileged/capAdd/env/port）；仅支持默认网络或自定义 Docker 网络，不提供内置 host/none 网络模式与 GPU 映射。
- AC-2 的应用接口/页面/WebSocket 已在 `ffos-app dev` 网关下验证；真实 ffos 系统安装 `.opkg`（专用用户、systemd `SupplementaryGroups=docker`、`/apps/<id>/` 网关）待目标环境验收。
- AC-7 的 ffos 设置 API 自动化测试通过；应用设置页在 `ffos-app dev` 下走降级只读路径，真实 root/systemctl 的读写与重启流程及设置页手工验收待目标环境执行。风险已登记在 `测试记录/测试报告.md`。

## 变更记录

| 日期 | 变更内容 | 原因 |
| --- | --- | --- |
| 2026-12-23 | 新建需求卡 | 用户提出为 ffos 做 Docker 管理工具（与飞牛实现不同） |
| 2026-12-23 | 最终整分支审查修复完成并通过自动化/本机 Docker 冒烟/沙箱浏览器验证；状态更新为已完成（待真机验收） | TASK-001 最终审查修复、文档审核与测试记录 |
| 2026-12-23 | 新增 AC-9 镜像仓库（Docker Hub 公开仓库搜索/标签/拉取）；镜像页清理拆分为悬空/所有未使用两入口 | 用户要求对齐飞牛镜像仓库并拆分清理操作 |
| 2026-12-23 | 修正 AC-9 默认列表排序：空关键词不再追加 `ordering=-pull_count`，改为 Docker Hub 默认推荐排序，避免刷下载量镜像占据前列 | 用户反馈与飞牛排序不一致且低星高下载量疑似刷量 |
| 2026-12-23 | 新增 AC-10 本地镜像直接运行（飞牛核心参数弹窗、后端 privileged/capAdd/capDrop） | 用户要求本地镜像页可直接运行镜像并参考飞牛参数 |
| 2026-12-23 | AC-10 补充镜像默认暴露端口自动预填（`/api/images/inspect`） | 用户反馈镜像默认端口映射不显示会导致手填困难 |
