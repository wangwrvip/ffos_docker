# ffos Docker 管理应用（com.ffos.docker）

`ffos_docker` 是 ffos 平台上的独立 Docker 管理应用：Vue 3 + TypeScript + Vite 前端（源码 `frontend/`，构建产物 `ui/`）与 Go 后端（`server/`）打包为 `.opkg`，安装后在 ffos 桌面的 iframe 窗口中运行。应用以专用非特权用户运行，通过 manifest `permissions: ["docker"]` 获得 `docker` 组权限访问 `/var/run/docker.sock`；需要 root 的 Docker daemon 设置由 ffos 主仓管理员 API 代为执行。

完整模块设计、接口协议与数据流见 [docs/开发文档/详细设计/docker/README.md](docs/开发文档/详细设计/docker/README.md)，需求与验收见 [docs/开发文档/需求分析/REQ-001-ffos-docker-manager.md](docs/开发文档/需求分析/REQ-001-ffos-docker-manager.md)。

## 功能范围

- **容器**：列表、详情、创建、启动/停止/重启、删除、日志流式查看、exec 交互终端（支持 resize）、一次性资源统计；列表提供「打开链接」（运行中且有 TCP 公开端口时，单端口直接打开、多端口下拉选择，经 ffos Host Bridge `ffos:open` 打开）、「Shell」（运行中跳详情并自动打开终端）与「日志」（跳详情并自动开始日志流）；创建支持名称、重启策略、网络、CPU/内存限制、端口映射、绑定挂载、环境变量、高权限（`privileged`）、Linux 能力增删（`capAdd`/`capDrop`）与启动命令。
- **镜像**：列表、拉取（WebSocket 进度流）、运行、删除、清理（区分“清理悬空镜像”与“清理所有未使用镜像”）。镜像页每行提供「运行」：参考飞牛核心参数弹出配置窗口（容器名、重启策略、网络、CPU/内存、端口、存储映射与读写权限、环境变量、高权限、能力增删、启动命令、创建后立即启动），打开弹窗自动读取镜像声明的默认暴露端口并预填端口映射（本地端口默认等于容器端口，可修改/删除），悬空镜像按完整镜像 ID 运行；创建后启动失败时保留已创建容器并提示原因。
- **镜像仓库**：搜索 Docker Hub 公开镜像仓库（关键词 + 分页；无关键词时默认展示 Docker Hub 推荐排序的热门镜像列表（与飞牛一致，不按下载量强制排序））、查看仓库标签并选择标签拉取；仓库图标由后端从 Docker Hub 仓库页面获取并缓存（加载失败回退首字母图标）；后端直连 Docker Hub v2 API（支持 `HTTP(S)_PROXY` 环境变量；未配置时回退读取 `/etc/docker/daemon.json` 的 `proxies`，并可用 `FFOS_DOCKER_HUB_API` 覆盖 API 根地址）。
- **Compose 项目**：创建/保存 compose 文件、列表、up/down/stop/start/restart/build、日志流、删除；仅 ffos 数据目录下托管的项目可执行动作。
- **网络**：列表、创建、删除。
- **系统信息与设置**：展示 Docker 版本、API 版本、存储驱动、data-root、镜像源；设置页通过 ffos 平台 API 读写 `daemon.json` 白名单字段（`registry-mirrors`、`proxies`、`data-root`、`live-restore`）。
- **权限**：应用后端所有接口仅管理员可用（`X-Ffos-Role=admin`，由 ffos 网关注入，不信任客户端自带头）；监听 Unix socket 时以 `0600` 权限创建，仅属主（ffos 网关）可连接。
- **交互**：确认类操作（删除容器/镜像/项目/网络、清理镜像、保存并重启 Docker）使用应用内自定义确认弹窗，适配 ffos iframe sandbox 禁用原生 `confirm` 的限制。

## 前置条件

- Docker Engine ≥ 20.10（API ≥ 1.41），宿主机存在 `/var/run/docker.sock`。
- 宿主机存在 `docker` 组；ffos 安装带 `permissions: ["docker"]` 的应用时校验该组与 socket，并在 systemd 单元注入 `SupplementaryGroups=docker`。
- `docker compose` v2 CLI（缺失时仅 Compose 功能返回 503 `COMPOSE_UNAVAILABLE`，其余功能不受影响）。
- 构建后端：Go 1.22+。
- 构建前端：Node ≥ 18（仅构建与类型检查需要，运行时不需要 Node）。
- 本机开发调试需要 ffos 主仓构建出的 `ffos-app`（`make -C ../ffos ffos-app`）。

## 构建、测试与打包

前端依赖与脚本定义在 `frontend/package.json`，版本锁定在 `frontend/package-lock.json`。

```bash
make web-install   # 安装前端依赖（npm ci）
make web-test      # 前端类型检查（vue-tsc --noEmit）、确认弹窗、容器运行表单与容器页快捷操作逻辑测试
make web-build     # 构建前端资源到 ui/
make build         # 构建 Go 后端到 bin/server
make test          # 运行后端 Go 测试
make pack          # 构建前后端并生成 dist/com.ffos.docker.opkg
make clean         # 清理 bin、dist、ui 与 frontend/node_modules
```

`make pack` 调用的 `scripts/pack-app.sh` 只打包运行时白名单：`manifest.json`、`icon.svg`、`bin/server`、`ui/`（`ui/index.html`、`ui/assets/*`），以及存在时的 `app-key.json`；源码 `frontend/`、`server/`、文档 `docs/`、工具 `tools/`、脚本 `scripts/`、构建文件与本机凭据 `fnos.host` 等都不会进入 `.opkg`。`bin/server` 仍是未构建的占位脚本、缺少 `bin/server` 或缺少 `ui/` 目录时会拒绝打包并提示先执行对应构建命令。

## 本地开发与冒烟

```bash
# 在应用根目录启动（ffos-app 位于相邻 ffos 主仓）
../ffos/build/ffos-app dev . --listen 127.0.0.1:18090 --no-browser

# 验证后端系统信息接口（dev 模式默认注入管理员身份头）
curl -sS http://127.0.0.1:18090/apps/com.ffos.docker/api/system/info

# 浏览器打开应用页面
# http://127.0.0.1:18090/apps/com.ffos.docker/
```

`ffos-app dev` 不做登录与 CSRF 校验，仅限本机开发调试，不能用于生产。运行时可通过环境变量覆盖配置：`FFOS_APP_SOCKET`（Unix socket 监听路径，优先于端口）、`FFOS_APP_PORT`（默认 `18090`）、`FFOS_APP_DATA_DIR`（Compose 项目文件目录，默认 `data`）、`FFOS_DOCKER_SOCKET`（默认 `/var/run/docker.sock`）。

## 安装授权（app-key.json）

ffos 安装应用时校验开发者向平台方申请的 `app-key.json`：该文件由平台方用离线 Ed25519 私钥为 `id=com.ffos.docker`、`name=Docker 管理` 签发后放入工程根，打包时原样进入 `.opkg`。

- **平台私钥绝不能提交到仓库或放入应用目录**；`app-key.json` 是公开签名文件，不包含私钥。
- 缺失 `app-key.json` 时 `ffos-app validate` 与 `make pack` 仍可运行，但上传到 ffos 安装会返回 403 `APP_KEY_INVALID`。
- 签发与校验命令见 ffos 主仓 `docs/app-dev/guide.md`；本仓不预置任何平台私钥，也绝不提交平台私钥。

## 设置 API 依赖

设置页需要 ffos 主仓提供管理员接口 `GET/PATCH /api/v1/docker/settings`（管理员会话 + `PATCH` 需 `X-CSRF-Token`；ffos 侧校验白名单字段、原子写入 `/etc/docker/daemon.json`、重启 `docker.service` 并记录审计）。

- 在完整 ffos 平台中，设置页可读写 daemon 配置。
- 在 `ffos-app dev` 或平台未提供该接口时（404/不可用），设置页自动降级为只读展示 `/api/system/info` 信息，不阻塞容器、镜像、Compose 与网络页面。

## 打包与安装

```bash
make pack
# 生成 dist/com.ffos.docker.opkg
ffos-app validate .
```

将生成的 `.opkg` 上传到 ffos 应用中心安装（安装时需通过 `app-key.json` 授权校验与宿主机 `docker` 组/socket 检查），安装后访问 `/apps/com.ffos.docker/`。应用自身接口与静态资源均使用相对路径，适配 ffos 网关子路径；平台 API（`/api/v1/auth/me`、`/api/v1/docker/settings`）为同源根路径的明确例外。
