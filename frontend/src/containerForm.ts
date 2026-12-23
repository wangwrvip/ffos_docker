import type {
  ContainerPortMapping,
  ContainerVolumeMapping,
  CreateContainerRequest,
} from './types'

/** 运行容器表单中的一行端口映射输入（输入值可能为 number 由 number 输入框产生）。 */
export interface ContainerPortRow {
  /** 宿主机（本地）端口文本。 */
  hostPort: string | number
  /** 容器端口文本。 */
  containerPort: string | number
  /** 协议：tcp/udp/sctp，缺省 tcp。 */
  protocol: string
}

/** 运行容器表单中的一行存储挂载输入。 */
export interface ContainerMountRow {
  /** 宿主机绝对路径。 */
  hostPath: string
  /** 容器内绝对路径。 */
  containerPath: string
  /** true 表示只读（:ro），false 表示读写。 */
  readOnly: boolean
}

/** 运行容器表单中的一行环境变量输入（键/值分开填写）。 */
export interface ContainerEnvRow {
  /** 环境变量名。 */
  key: string
  /** 环境变量值，可为空串。 */
  value: string
}

/** 容器运行弹窗的完整输入状态；字符串字段兼容 number 输入框产生的数字。 */
export interface ContainerRunFormInput {
  /** 容器名。 */
  name: string
  /** 镜像引用（或镜像 ID）。 */
  image: string
  /** 重启策略（no/always/on-failure/unless-stopped）。 */
  restartPolicy: string
  /** 可选网络名；空串表示使用 Docker 默认网络。 */
  network: string
  /** 内存限制（MiB，空串不限制）。 */
  memoryMiB: string | number
  /** CPU 限制（核，空串不限制）。 */
  cpuCores: string | number
  /** 是否以高权限模式运行。 */
  privileged: boolean
  /** 额外添加的 Linux 能力（逗号/空白分隔）。 */
  capAdd: string
  /** 移除的 Linux 能力（逗号/空白分隔）。 */
  capDrop: string
  /** 启动命令文本（支持单/双引号与反斜杠转义）。 */
  command: string
  /** 端口映射行。 */
  ports: ContainerPortRow[]
  /** 存储挂载行。 */
  mounts: ContainerMountRow[]
  /** 环境变量行。 */
  env: ContainerEnvRow[]
}

/** 容器名规则：与飞牛一致，2-64 个字符，首字符为字母或数字，其余允许字母数字下划点中划。 */
const containerNameRe = /^[a-zA-Z0-9][a-zA-Z0-9_.-]+$/
/** 镜像引用规则：与后端 imageRe 保持一致，允许仓库路径、标签、端口与摘要字符。 */
const imageRe = /^[a-zA-Z0-9][a-zA-Z0-9._/:@-]*$/
/** 网络名规则：与后端 idRe 保持一致。 */
const networkRe = /^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/
/** Linux 能力名称规则：必须大写字母开头，仅允许大写字母、数字与下划线。 */
const capabilityRe = /^[A-Z][A-Z0-9_]*$/
/** 允许的重启策略，与后端 buildCreateContainerRequest 白名单一致。 */
const restartPolicies = ['no', 'always', 'on-failure', 'unless-stopped']
/** 允许的端口协议，与后端一致。 */
const protocols = ['tcp', 'udp', 'sctp']
/** 能力名称最大长度与最大数量，与后端限制一致。 */
const MAX_CAPABILITY_LENGTH = 64
const MAX_CAPABILITY_COUNT = 64

/**
 * 解析启动命令文本为 argv 数组：
 * 以空白分词，支持单引号/双引号包裹含空格参数，双引号内与引号外可用反斜杠转义；
 * 引号或转义未闭合时抛出中文错误。
 */
function parseCommand(input: string): string[] {
  const text = input.trim()
  if (text === '') return []
  const tokens: string[] = []
  let current = ''
  let inToken = false
  let quote: '"' | "'" | null = null
  for (let i = 0; i < text.length; i++) {
    const ch = text[i]
    if (quote !== null) {
      if (quote === '"' && ch === '\\') {
        i++
        if (i >= text.length) {
          throw new Error('命令格式错误：双引号内反斜杠未闭合')
        }
        current += text[i]
        continue
      }
      if (ch === quote) {
        quote = null
        continue
      }
      current += ch
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      inToken = true
      continue
    }
    if (ch === '\\') {
      i++
      if (i >= text.length) {
        throw new Error('命令格式错误：反斜杠未闭合')
      }
      current += text[i]
      inToken = true
      continue
    }
    if (/\s/.test(ch)) {
      if (inToken) {
        tokens.push(current)
        current = ''
        inToken = false
      }
      continue
    }
    current += ch
    inToken = true
  }
  if (quote !== null) {
    throw new Error('命令格式错误：引号未闭合')
  }
  if (inToken) {
    tokens.push(current)
  }
  return tokens
}

/**
 * 解析能力文本为去重后的大写能力名称数组：
 * 以逗号或空白分隔，统一转大写并去重；空项忽略，格式不合法或超限时抛出中文错误。
 */
function parseCapabilities(input: string): string[] {
  const result: string[] = []
  const seen = new Set<string>()
  for (const raw of input.split(/[\s,]+/)) {
    const item = raw.trim()
    if (item === '') continue
    const capability = item.toUpperCase()
    if (
      capability.length > MAX_CAPABILITY_LENGTH ||
      !capabilityRe.test(capability)
    ) {
      throw new Error(
        `能力名称格式错误：${item}（应为大写字母开头的字母/数字/下划线，如 NET_ADMIN）`,
      )
    }
    if (!seen.has(capability)) {
      seen.add(capability)
      result.push(capability)
    }
  }
  if (result.length > MAX_CAPABILITY_COUNT) {
    throw new Error(`能力数量过多（最多 ${MAX_CAPABILITY_COUNT} 项）`)
  }
  return result
}

/** 镜像默认暴露端口（来自 GET /api/images/inspect 的 exposedPorts 元素）。 */
export interface ImageExposedPortDefault {
  /** 容器端口（1-65535）。 */
  port: number
  /** 协议（tcp/udp/sctp）；缺省按 tcp 处理。 */
  protocol?: string
}

/**
 * 把镜像默认暴露端口转换为待填写的端口映射行：
 * 默认让本地端口与容器端口相同（与飞牛一致，用户可在表单中修改），协议转小写缺省 tcp；
 * 非法端口（非 1-65535 整数）忽略，避免把脏数据带入提交。
 */
export function defaultPortRows(exposed: ImageExposedPortDefault[]): ContainerPortRow[] {
  const rows: ContainerPortRow[] = []
  for (const item of exposed) {
    if (!Number.isInteger(item.port) || item.port < 1 || item.port > 65535) {
      continue
    }
    const protocol = (item.protocol || 'tcp').trim().toLowerCase() || 'tcp'
    rows.push({
      hostPort: String(item.port),
      containerPort: String(item.port),
      protocol,
    })
  }
  return rows
}

/**
 * 校验并组装 POST /api/containers 请求体：
 * 覆盖飞牛核心运行参数（名称、重启策略、CPU/内存、网络、端口、挂载、环境变量、命令、
 * 高权限与能力增删）；所有校验错误抛出可直接展示的中文 Error。
 */
export function buildContainerRunRequest(
  form: ContainerRunFormInput,
): CreateContainerRequest {
  /** 容器名：2-64 字符，满足 Docker 命名规则。 */
  const name = form.name.trim()
  if (name.length < 2 || name.length > 64) {
    throw new Error('容器名需为 2-64 个字符')
  }
  if (!containerNameRe.test(name)) {
    throw new Error('容器名只能包含字母、数字、下划线、点和中划线，且需以字母或数字开头')
  }

  /** 镜像引用：必填，允许标签/摘要/镜像 ID。 */
  const image = form.image.trim()
  if (image === '') {
    throw new Error('请输入镜像')
  }
  if (!imageRe.test(image)) {
    throw new Error(`镜像引用格式错误：${image}`)
  }

  /** 重启策略：缺省 no，仅允许后端白名单值。 */
  const restartPolicy = form.restartPolicy === '' ? 'no' : form.restartPolicy
  if (!restartPolicies.includes(restartPolicy)) {
    throw new Error(`重启策略无效：${restartPolicy}`)
  }

  /** 网络名：空串表示默认网络；非空时校验名称字符。 */
  const network = form.network.trim()
  if (network !== '' && !networkRe.test(network)) {
    throw new Error(`网络名称格式错误：${network}`)
  }

  /** 内存限制：MiB → 字节，要求正数且换算后为安全整数。 */
  const memoryText = String(form.memoryMiB ?? '').trim()
  let memory = 0
  if (memoryText !== '') {
    const mib = Number(memoryText)
    if (!Number.isFinite(mib) || mib <= 0) {
      throw new Error('内存限制必须为大于 0 的数值（MiB）')
    }
    memory = Math.round(mib * 1024 * 1024)
    if (!Number.isSafeInteger(memory) || memory <= 0) {
      throw new Error('内存限制数值过大')
    }
  }

  /** CPU 限制：核 → nanoCpus，要求正数且换算后为安全整数。 */
  const cpuText = String(form.cpuCores ?? '').trim()
  let nanoCpus = 0
  if (cpuText !== '') {
    const cores = Number(cpuText)
    if (!Number.isFinite(cores) || cores <= 0) {
      throw new Error('CPU 限制必须为大于 0 的数值（核）')
    }
    nanoCpus = Math.round(cores * 1e9)
    if (!Number.isSafeInteger(nanoCpus) || nanoCpus <= 0) {
      throw new Error('CPU 限制数值过大')
    }
  }

  /** 端口映射：空白行跳过；单个非空行必须同时有本地端口与容器端口。 */
  const ports: ContainerPortMapping[] = []
  for (const [index, row] of form.ports.entries()) {
    const hostText = String(row.hostPort ?? '').trim()
    const containerText = String(row.containerPort ?? '').trim()
    if (hostText === '' && containerText === '') continue
    if (hostText === '' || containerText === '') {
      throw new Error(`第 ${index + 1} 个端口映射格式错误：请填写本地端口与容器端口`)
    }
    const hostPort = Number(hostText)
    const containerPort = Number(containerText)
    if (
      !Number.isInteger(hostPort) ||
      hostPort < 1 ||
      hostPort > 65535 ||
      !Number.isInteger(containerPort) ||
      containerPort < 1 ||
      containerPort > 65535
    ) {
      throw new Error(`第 ${index + 1} 个端口映射格式错误：端口需为 1-65535 的整数`)
    }
    const protocol = (row.protocol || 'tcp').trim().toLowerCase()
    if (!protocols.includes(protocol)) {
      throw new Error(`第 ${index + 1} 个端口映射协议错误：${row.protocol}`)
    }
    ports.push({ hostPort, containerPort, protocol })
  }

  /** 绑定挂载：空白行跳过；路径必须为绝对路径且不含换行/NUL。 */
  const volumes: ContainerVolumeMapping[] = []
  for (const [index, row] of form.mounts.entries()) {
    const hostPath = row.hostPath.trim()
    const containerPath = row.containerPath.trim()
    if (hostPath === '' && containerPath === '') continue
    if (hostPath === '' || containerPath === '') {
      throw new Error(`第 ${index + 1} 个挂载配置错误：请填写宿主机路径与容器路径`)
    }
    if (
      !hostPath.startsWith('/') ||
      !containerPath.startsWith('/') ||
      /[\x00\r\n]/.test(hostPath + containerPath)
    ) {
      throw new Error(`第 ${index + 1} 个挂载路径必须为绝对路径且不含换行`)
    }
    const item: ContainerVolumeMapping = { hostPath, containerPath }
    if (row.readOnly) {
      item.readOnly = true
    }
    volumes.push(item)
  }

  /** 环境变量：键空且值为空的行跳过；键不得包含空白/等号/控制字符，值不得含换行/NUL。 */
  const env: string[] = []
  for (const [index, row] of form.env.entries()) {
    const key = row.key.trim()
    const value = row.value ?? ''
    if (key === '' && value === '') continue
    if (key === '') {
      throw new Error(`第 ${index + 1} 个环境变量缺少变量名`)
    }
    if (/[=\s\x00-\x1f]/.test(key)) {
      throw new Error(`第 ${index + 1} 个环境变量名格式错误：${key}`)
    }
    if (/[\x00\r\n]/.test(value)) {
      throw new Error(`第 ${index + 1} 个环境变量值不能包含换行或 NUL`)
    }
    env.push(`${key}=${value}`)
  }

  /** 能力增删与启动命令。 */
  const capAdd = parseCapabilities(form.capAdd)
  const capDrop = parseCapabilities(form.capDrop)
  const cmd = parseCommand(form.command)

  const req: CreateContainerRequest = {
    name,
    image,
    restartPolicy,
  }
  if (cmd.length > 0) req.cmd = cmd
  if (ports.length > 0) req.ports = ports
  if (volumes.length > 0) req.volumes = volumes
  if (env.length > 0) req.env = env
  if (network !== '') req.network = network
  if (memory > 0) req.memory = memory
  if (nanoCpus > 0) req.nanoCpus = nanoCpus
  if (form.privileged) req.privileged = true
  if (capAdd.length > 0) req.capAdd = capAdd
  if (capDrop.length > 0) req.capDrop = capDrop
  return req
}
