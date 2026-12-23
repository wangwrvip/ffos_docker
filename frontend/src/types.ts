/**
 * 前后端 JSON 契约类型定义。
 * 所有字段均与 server/ 下 Go 结构体的 json tag 一一对应，改动时需同步两端。
 */

/** GET /api/system/info 响应。 */
export interface SystemInfo {
  /** Docker daemon 版本号。 */
  dockerVersion: string
  /** 后端协商到的 Docker API 版本。 */
  apiVersion: string
  /** daemon 操作系统类型（linux 等）。 */
  os: string
  /** 宿主机 CPU 架构。 */
  arch: string
  /** Docker data-root 路径。 */
  rootDir: string
  /** 当前存储驱动（overlay2 等）。 */
  storageDriver: string
  /** 容器总数。 */
  containers: number
  /** 运行中容器数。 */
  containersRunning: number
  /** 镜像总数。 */
  images: number
  /** 镜像源列表，始终为数组。 */
  registryMirrors: string[]
}

/** 容器端口映射（容器列表/详情中的只读表示）。 */
export interface ContainerPort {
  /** 宿主机绑定地址，未绑定为空串。 */
  ip: string
  /** 容器内端口。 */
  privatePort: number
  /** 宿主机公开端口，未公开为 0。 */
  publicPort: number
  /** 协议（tcp/udp/sctp）。 */
  type: string
}

/** 创建容器请求中的端口映射项。 */
export interface ContainerPortMapping {
  /** 宿主机绑定地址（可选）。 */
  hostIp?: string
  /** 宿主机端口（1-65535）。 */
  hostPort: number
  /** 容器端口（1-65535）。 */
  containerPort: number
  /** 协议（tcp/udp/sctp，缺省 tcp）。 */
  protocol?: string
}

/** 创建容器请求中的绑定挂载项。 */
export interface ContainerVolumeMapping {
  /** 宿主机绝对路径。 */
  hostPath: string
  /** 容器内绝对路径。 */
  containerPath: string
  /** 是否只读挂载（:ro）。 */
  readOnly?: boolean
}

/** POST /api/containers 请求体。 */
export interface CreateContainerRequest {
  /** 容器名（必填）。 */
  name: string
  /** 镜像引用（必填）。 */
  image: string
  /** 覆盖容器启动命令。 */
  cmd?: string[]
  /** 环境变量列表（KEY=VALUE）。 */
  env?: string[]
  /** 端口映射列表。 */
  ports?: ContainerPortMapping[]
  /** 绑定挂载列表。 */
  volumes?: ContainerVolumeMapping[]
  /** 重启策略。 */
  restartPolicy?: string
  /** 加入的网络名称。 */
  network?: string
  /** 内存上限（字节）。 */
  memory?: number
  /** CPU 配额（纳核）。 */
  nanoCpus?: number
  /** 是否以高权限模式运行。 */
  privileged?: boolean
  /** 额外添加的 Linux 能力名称（大写）。 */
  capAdd?: string[]
  /** 移除的 Linux 能力名称（大写）。 */
  capDrop?: string[]
}

/** 容器列表中的单条摘要。 */
export interface ContainerSummary {
  id: string
  name: string
  image: string
  imageId: string
  command: string
  /** 容器当前状态（running/exited/created 等）。 */
  state: string
  /** 人类可读状态文本。 */
  status: string
  /** 创建时间（Unix 秒）。 */
  created: number
  ports: ContainerPort[]
  labels: Record<string, string>
  /** 所属 Compose 项目名，非 Compose 容器为空串。 */
  composeProject: string
}

/** 容器详情中的运行状态。 */
export interface ContainerState {
  running: boolean
  status: string
  exitCode: number
  startedAt: string
  finishedAt: string
}

/** 容器详情中的配置子集。 */
export interface ContainerConfig {
  env: string[]
  cmd: string[]
  entrypoint: string[]
  labels: Record<string, string>
}

/** 容器挂载点。 */
export interface ContainerMount {
  source: string
  destination: string
  mode: string
  rw: boolean
}

/** 容器接入的网络。 */
export interface ContainerNetwork {
  name: string
  ipAddress: string
}

/** GET /api/containers/{id} 响应。 */
export interface ContainerDetail {
  id: string
  name: string
  image: string
  imageId: string
  created: string
  state: ContainerState
  config: ContainerConfig
  mounts: ContainerMount[]
  networks: ContainerNetwork[]
}

/** GET /api/containers/{id}/stats 响应。 */
export interface ContainerStats {
  /** CPU 使用率百分比。 */
  cpuPercent: number
  /** 当前内存使用量（字节，已扣除 cache）。 */
  memoryUsage: number
  /** 内存上限（字节）。 */
  memoryLimit: number
  /** 内存使用率百分比。 */
  memoryPercent: number
  /** 累计接收字节数。 */
  networkRx: number
  /** 累计发送字节数。 */
  networkTx: number
  /** 累计块设备读取字节数。 */
  blockRead: number
  /** 累计块设备写入字节数。 */
  blockWrite: number
  /** 进程数。 */
  pids: number
}

/** 镜像列表中的单条摘要。 */
export interface ImageSummary {
  /** 镜像完整内容摘要（sha256:...）。 */
  id: string
  repoTags: string[]
  repoDigests: string[]
  size: number
  /** 创建时间（Unix 秒）。 */
  created: number
  containers: number
}

/** 镜像声明的默认暴露端口。 */
export interface ImageExposedPort {
  /** 容器端口（1-65535）。 */
  port: number
  /** 协议（tcp/udp/sctp）。 */
  protocol: string
}

/** GET /api/images/inspect 响应。 */
export interface ImageInspect {
  /** 镜像完整内容摘要（sha256:...）。 */
  id: string
  /** 镜像标签列表。 */
  repoTags: string[]
  /** 默认暴露端口列表，已排序。 */
  exposedPorts: ImageExposedPort[]
}

/** 镜像拉取进度帧。 */
export interface ImagePullProgress {
  type: 'progress'
  status: string
  id?: string
  progress?: string
  current?: number
  total?: number
}

/** 镜像拉取完成帧。 */
export interface ImagePullDone {
  type: 'done'
}

/** 镜像拉取错误帧。 */
export interface ImagePullError {
  type: 'error'
  code: string
  message: string
}

/** 镜像拉取 WebSocket 服务端帧联合类型。 */
export type ImagePullMessage = ImagePullProgress | ImagePullDone | ImagePullError

/** 网络列表中的单条摘要。 */
export interface NetworkSummary {
  id: string
  name: string
  driver: string
  scope: string
  subnet: string
  gateway: string
  containers: number
}

/** POST /api/networks 请求体。 */
export interface CreateNetworkRequest {
  name: string
  driver: string
  subnet: string
}

/** Compose 项目下的单个容器摘要。 */
export interface ComposeContainer {
  id: string
  name: string
  state: string
  status: string
  service: string
}

/** GET /api/compose 中的单个项目视图。 */
export interface ComposeProject {
  name: string
  /** 是否存在 <dataDir>/compose/<name>/docker-compose.yml。 */
  managed: boolean
  /** 相对项目目录的 Compose 文件名；非 managed 为空串。 */
  composeFile: string
  containers: ComposeContainer[]
  runningCount: number
}

/** Compose CLI 动作/删除的响应体（非零退出码也按 200 返回）。 */
export interface ComposeResult {
  exitCode: number
  stdout: string
  stderr: string
}

/** 容器/Compose 日志 WebSocket 服务端帧。 */
export type LogServerMessage =
  | { type: 'log'; stream: string; text: string }
  | { type: 'error'; code: string; message: string }
  | { type: 'end' }

/** exec 终端 WebSocket 服务端帧。 */
export type ExecServerMessage =
  | { type: 'output'; stream: string; data: string }
  | { type: 'exit'; code?: number }
  | { type: 'error'; code: string; message: string }

/** Docker Hub 仓库搜索结果的单个仓库条目。 */
export interface RegistryRepo {
  /** 仓库名（官方镜像为 nginx，其他为 namespace/name）。 */
  name: string
  /** 仓库简介。 */
  shortDescription: string
  /** Docker Hub 星标数。 */
  stars: number
  /** 累计拉取次数。 */
  pulls: number
  /** 是否官方镜像。 */
  official: boolean
  /** 是否自动化构建镜像。 */
  automated: boolean
}

/** GET /api/registry/search 响应。 */
export interface RegistrySearchResult {
  total: number
  page: number
  pageSize: number
  results: RegistryRepo[]
}

/** 镜像仓库标签列表中的单个标签。 */
export interface RegistryTag {
  /** 标签名。 */
  name: string
  /** 压缩镜像大小（字节）。 */
  size: number
  /** 最后更新时间（Unix 秒；解析失败为 0）。 */
  updatedAt: number
  /** 镜像摘要（可能为空串）。 */
  digest: string
}

/** GET /api/registry/tags 响应。 */
export interface RegistryTagsResult {
  total: number
  page: number
  pageSize: number
  results: RegistryTag[]
}

/** ffos 平台 daemon 设置模型（与 ffos 主仓 daemon.json 白名单一致）。 */
export interface DockerSettings {
  /** 镜像源列表（对应 daemon.json registry-mirrors）。 */
  registryMirrors: string[]
  /** 代理配置（http-proxy/https-proxy/no-proxy）。 */
  proxies: {
    'http-proxy': string
    'https-proxy': string
    'no-proxy': string
  }
  /** Docker data-root 路径。 */
  dataRoot: string
  /** live-restore 开关。 */
  liveRestore: boolean
}

/** ffos 平台 docker daemon 运行状态。 */
export interface DaemonStatus {
  /** Docker 服务是否处于 active 状态。 */
  active: boolean
}

/** GET/PATCH /api/v1/docker/settings 响应。 */
export interface PlatformSettingsResponse {
  settings: DockerSettings
  status: DaemonStatus
}

/** GET /api/v1/auth/me 响应中前端需要的最小字段。 */
export interface AuthMeResponse {
  user?: Record<string, unknown>
  csrfToken: string
}
