# REQ-002：容器页操作对齐飞牛（打开链接、Shell 等）

| 属性 | 值 |
| --- | --- |
| 需求编号 | REQ-002 |
| 状态 | 已完成（待真机验收） |
| 涉及模块 | 详细设计/docker/README.md |
| 关联任务 | TASK-002 |

## 背景

当前容器列表只有「启动 / 停止 / 重启 / 删除」与名称进详情；查看日志或打开交互终端需要进入详情页后手动点击按钮。飞牛 Docker 容器列表提供更直接的操作入口，例如按端口映射「打开链接」（快捷访问）、「Shell」终端、「运行日志」与「详情」等，减少多次跳转。

ffos 应用运行在 sandbox 为 `allow-scripts allow-same-origin allow-forms allow-downloads` 的 iframe 中，不含 `allow-popups`，直接 `window.open` 会被浏览器阻止；因此「打开链接」需复用 ffos Host Bridge 的 `ffos:open` 消息由宿主在新标签打开，或独立加载时使用普通新标签打开。

## 目标

- 容器列表为运行中且存在有效 TCP 端口映射的容器提供「打开链接」快捷入口；单个端口可直接打开，多个端口按映射列表选择后打开。
- 容器列表提供「Shell」入口（仅运行中容器显示）：跳转到容器详情并自动启动现有 exec 交互终端，不重复实现终端协议。
- 容器列表提供「日志」入口：跳转到容器详情并自动开始现有日志流，不重复实现日志协议。
- 保留并复用现有详情页、启动/停止/重启/删除与终端/日志实现；不新增后端 API。

## 范围

- 包含：
  - 容器列表「打开链接」入口：过滤运行中容器的 TCP 端口映射（`publicPort` 为 1-65535 整数），支持单端口直接打开与多端口选择菜单；目标 URL 使用当前页面协议的 `http/https`、当前页面 hostname 与映射的公开端口；优先通过 Host Bridge `ffos:open` 请求宿主打开，独立页面回退 `window.open(..., 'noopener,noreferrer')`。
  - 容器列表「Shell」入口（运行中显示）：跳转 `/containers/<id>?panel=terminal`，容器详情加载成功后按 query 自动打开现有终端；非运行容器不自动启动终端。
  - 容器列表「日志」入口：跳转 `/containers/<id>?panel=logs`，容器详情加载成功后按 query 自动开始现有日志流（运行中与已停止容器均可看日志）；未知 `panel` 值忽略。
  - 复用现有详情页与终端/日志逻辑，保持容器详情原有手动按钮、启停重启删除与详情跳转行为不变；补充前端纯逻辑测试、类型检查、构建与浏览器冒烟。
- 不包含：
  - 复制容器配置、导出容器、重置/升级容器镜像、Compose 容器特殊操作。
  - 自定义域名/`fnDomain` 映射、HTTPS/HTTP 之外的 URL 协议、UDP/SCTP 端口打开链接、将容器内端口转换为未宿主机发布的端口。
  - 后端 Docker API、权限模型或宿主机网络改动。

## 验收标准

| 编号 | 验收项 | 判定方式 |
| --- | --- | --- |
| AC-1 | 运行中且有有效 TCP 公开端口的容器显示「打开链接」；单端口点击打开 `http(s)://<当前页面hostname>:<publicPort>`；多端口下拉/菜单显示 `公开端口 → 容器端口`，选择后打开对应地址；未运行、无 TCP 端口或端口非法的容器不显示/不加入可选项；在 ffos iframe sandbox 中通过 `ffos:open` Host Bridge 请求宿主打开且 URL 为 http/https，独立页面回退新标签打开且拒绝 javascript: 等非法 URL | 前端纯逻辑 Node 测试 + 类型检查/构建 + 浏览器（sandbox iframe / 独立页面）验证 |
| AC-2 | 运行中容器显示「Shell」入口，点击进入对应容器详情并通过 `?panel=terminal` 自动创建 exec 会话并打开 xterm 终端；已停止容器不显示 Shell 入口且带 `panel=terminal` 进入详情不会自动启动终端；详情页手动打开/关闭终端仍正常 | 前端纯逻辑测试 + 浏览器冒烟 + 现有 `TestExecRegistryTTLAndOwner`/`TestExecWSBidirectional` 等后端测试保持通过 |
| AC-3 | 容器列表提供「日志」入口，点击进入对应详情并通过 `?panel=logs` 自动开始日志流；运行中与已停止容器均可用；不认识的 `panel` 查询值被忽略；详情页手动开始/停止日志仍正常 | 前端纯逻辑测试 + 浏览器冒烟 + 现有日志 WS 测试保持通过 |
| AC-4 | 现有容器详情、启动/停止/重启/删除行为不受影响；全量 `make test`、`make web-test`、`make web-build`、`make pack`、文档检查通过 | 命令执行 + 浏览器冒烟；`doc_lint` 0 error / 0 warning |

## 变更记录

| 日期 | 变更内容 | 原因 |
| --- | --- | --- |
| 2026-12-23 | 新建 REQ-002：容器页操作对齐飞牛（打开链接、Shell、日志），确认本期范围为核心快捷操作，不包含复制/导出/重置/更新 | 用户要求将容器页面操作参考飞牛并作为独立任务（TASK-002，native） |
| 2026-12-23 | 完成实现：列表快捷访问（单端口按钮/多端口下拉，Host Bridge `ffos:open`）、Shell、日志入口与详情 `?panel` 自动启动；新增前端逻辑测试与 sandbox iframe 浏览器冒烟 | TASK-002 实施与验证 |
| 2026-12-23 | 代码审查 Important 项（安全拒绝分支测试）已补充；文档审核通过；状态更新为已完成（待真机验收，真实 ffos 桌面 Host Bridge 点击待环境验收） | TASK-002 收口 |
