import type { ContainerSummary } from './types'

/** 本应用在 ffos 中的唯一标识，用于 Host Bridge 消息。 */
const APP_ID = 'com.ffos.docker'

/** 可用于快捷访问的 TCP 端口映射。 */
export interface QuickAccessPort {
  /** 宿主机公开端口（1-65535）。 */
  publicPort: number
  /** 容器内端口。 */
  privatePort: number
  /** 协议，当前快捷访问只支持 tcp。 */
  protocol: 'tcp'
}

/** 容器详情页可自动打开的面板；空串表示不执行自动动作。 */
export type ContainerPanel = 'terminal' | 'logs' | ''

/**
 * 列出容器可用于「打开链接」的 TCP 公开端口：
 * 仅运行中容器；过滤 UDP/SCTP、无公开端口或公开端口非 1-65535 整数的映射；
 * 按 Docker 返回顺序保留，并按「公开端口+容器端口」去重，避免菜单出现重复项。
 */
export function listQuickAccessPorts(
  container: Pick<ContainerSummary, 'state' | 'ports'>,
): QuickAccessPort[] {
  if (container.state !== 'running') return []
  const result: QuickAccessPort[] = []
  const seen = new Set<string>()
  for (const port of container.ports ?? []) {
    if ((port.type || 'tcp').toLowerCase() !== 'tcp') continue
    if (!Number.isInteger(port.publicPort) || port.publicPort < 1 || port.publicPort > 65535) {
      continue
    }
    const key = `${port.publicPort}:${port.privatePort}`
    if (seen.has(key)) continue
    seen.add(key)
    result.push({
      publicPort: port.publicPort,
      privatePort: port.privatePort,
      protocol: 'tcp',
    })
  }
  return result
}

/**
 * 构造容器快捷访问 URL：
 * 仅接受 http/https 协议、非空主机名与 1-65535 整数端口；主机名中的路径、用户名、
 * 查询串等会被拒绝，避免把非预期内容拼进可打开地址。IPv6 主机保留方括号。
 */
export function buildAccessURL(protocol: string, hostname: string, port: number): string {
  const scheme =
    protocol === 'http:'
      ? 'http:'
      : protocol === 'https:'
        ? 'https:'
        : ''
  if (scheme === '') {
    throw new Error('打开链接仅支持 http/https 协议')
  }
  const host = hostname.trim()
  if (host === '') {
    throw new Error('打开链接缺少主机名')
  }
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error('打开链接端口必须为 1-65535 的整数')
  }

  const candidate = `${scheme}//${host}:${port}`
  let parsed: URL
  try {
    parsed = new URL(candidate)
  } catch {
    throw new Error('打开链接主机名格式错误')
  }
  // URL 解析后不得出现用户名、路径、查询串或 hash，且协议必须保持不变。
  if (
    parsed.protocol !== scheme ||
    parsed.username !== '' ||
    parsed.password !== '' ||
    parsed.pathname !== '/' ||
    parsed.search !== '' ||
    parsed.hash !== ''
  ) {
    throw new Error('打开链接主机名格式错误')
  }
  // 防止主机名被 URL 解析器重写为其他地址（IPv6 的方括号在 hostname 中可能被保留）。
  const expected = host.toLowerCase()
  const actual = parsed.hostname.toLowerCase()
  if (actual !== expected && actual !== expected.replace(/^\[|\]$/g, '')) {
    throw new Error('打开链接主机名格式错误')
  }
  return candidate
}

/** 把路由 query 的 panel 值收敛为白名单面板名；未知值返回空串。 */
export function panelFromQuery(value: unknown): ContainerPanel {
  if (value === 'terminal' || value === 'logs') return value
  return ''
}

/**
 * 在宿主或新标签打开容器链接：
 * iframe 内通过 ffos Host Bridge `ffos:open` 请求宿主打开（sandbox 无 allow-popups，
 * 直接 window.open 会被阻止）；独立页面回退 window.open；仅允许 http/https URL。
 */
export function openInHostOrTab(url: string): void {
  let parsed: URL
  try {
    parsed = new URL(url)
  } catch {
    throw new Error('打开链接格式错误')
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
    throw new Error('打开链接仅支持 http/https 协议')
  }
  if (parsed.username !== '' || parsed.password !== '') {
    throw new Error('打开链接不能包含用户名或密码')
  }
  if (typeof window === 'undefined') {
    throw new Error('当前环境不支持打开链接')
  }
  if (window.parent && window.parent !== window) {
    // 宿主协议：{ type:'ffos:open', v:1, appId, url }，由 ffos 校验 http(s) 后新标签打开。
    window.parent.postMessage(
      { type: 'ffos:open', v: 1, appId: APP_ID, url },
      '*',
    )
    return
  }
  // 独立页面（非 iframe）回退普通新标签；noopener/noreferrer 防止新页面反向操控本页。
  window.open(url, '_blank', 'noopener,noreferrer')
}
