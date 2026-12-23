import type {
  AuthMeResponse,
  DockerSettings,
  PlatformSettingsResponse,
} from './types'

/** 统一 API 错误类型，携带 HTTP 状态码与后端错误信封中的 code。 */
export class ApiError extends Error {
  /** HTTP 状态码（网络错误时为 0）。 */
  readonly status: number
  /** 后端错误信封中的错误码（如 BAD_REQUEST / DOCKER_UNAVAILABLE）。 */
  readonly code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

/** 后端错误信封结构：{"error":{"code":"...","message":"..."}}。 */
interface ErrorEnvelope {
  error?: {
    code?: string
    message?: string
  }
}

/** api() 的扩展初始化参数：body 传普通对象即可自动序列化为 JSON。 */
export interface ApiInit extends Omit<RequestInit, 'body'> {
  /** 请求体；传入对象/数组时以 JSON 发送。 */
  body?: unknown
}

/**
 * 把非 2xx 响应转换为 ApiError：
 * 优先解析后端统一错误信封里的 code/message，解析失败时退回 HTTP 状态码与状态文本。
 */
async function toApiError(res: Response): Promise<ApiError> {
  let code = `HTTP_${res.status}`
  let message = res.statusText || `请求失败（HTTP ${res.status}）`
  try {
    const data = (await res.json()) as ErrorEnvelope
    if (data && typeof data === 'object' && data.error) {
      if (typeof data.error.code === 'string' && data.error.code !== '') {
        code = data.error.code
      }
      if (typeof data.error.message === 'string' && data.error.message !== '') {
        message = data.error.message
      }
    }
  } catch {
    // 响应体不是 JSON（如网关 HTML 错误页）时保留状态码兜底信息。
  }
  return new ApiError(res.status, code, message)
}

/**
 * 构造应用内 API 的绝对 URL：
 * 以 document.baseURI 为基准解析 './api/<path>'，保证部署在 /apps/<id>/ 子路径下仍指向本应用。
 */
export function apiURL(path: string): URL {
  return new URL('./api/' + path.replace(/^\/+/, ''), document.baseURI)
}

/**
 * 调用本应用后端 REST API（相对路径，自动同源携带 Cookie）：
 * - body 为对象时自动 JSON 序列化并设置 Content-Type: application/json；
 * - 非 2xx 解析错误信封抛出 ApiError；
 * - 204 或空响应体返回 undefined。
 */
export async function api<T>(path: string, init: ApiInit = {}): Promise<T> {
  const { body, headers: rawHeaders, ...rest } = init
  const method = (rest.method ?? (body !== undefined ? 'POST' : 'GET')).toUpperCase()
  const headers = new Headers(rawHeaders)
  let payload: BodyInit | undefined
  if (body !== undefined) {
    headers.set('Content-Type', 'application/json')
    payload = JSON.stringify(body)
  } else if (method !== 'GET' && method !== 'HEAD') {
    // 无请求体的 POST/DELETE 也携带 JSON 头，与后端契约保持一致。
    headers.set('Content-Type', 'application/json')
  }

  const res = await fetch(apiURL(path).toString(), {
    credentials: 'same-origin',
    ...rest,
    method,
    headers,
    body: payload,
  })
  if (!res.ok) {
    throw await toApiError(res)
  }
  if (res.status === 204) {
    return undefined as T
  }
  const text = await res.text()
  if (text === '') {
    return undefined as T
  }
  return JSON.parse(text) as T
}

/**
 * 构造本应用 WebSocket 地址：
 * 以 document.baseURI 为基准解析 './api/<path>'，并把 http/https 协议替换为 ws/wss。
 */
export function wsURL(path: string): string {
  const url = apiURL(path)
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  return url.toString()
}

/**
 * 读取 ffos 平台 Docker daemon 设置：
 * 使用同源浏览器会话（credentials: 'same-origin'）；平台未提供接口或会话无效时抛出 ApiError，
 * 由设置页捕获后降级为只读。
 */
export async function getPlatformSettings(): Promise<PlatformSettingsResponse> {
  const res = await fetch('/api/v1/docker/settings', {
    credentials: 'same-origin',
    headers: { Accept: 'application/json' },
  })
  if (!res.ok) {
    throw await toApiError(res)
  }
  return (await res.json()) as PlatformSettingsResponse
}

/**
 * 更新 ffos 平台 Docker daemon 设置：
 * 1. 先 GET /api/v1/auth/me 取得当前会话的 csrfToken；
 * 2. 再 PATCH /api/v1/docker/settings，请求体为 settings 键的可选子集（不包裹在 settings 下），
 *    头部带 Content-Type 与 X-CSRF-Token，同源携带 Cookie。
 * 成功返回与 GET 相同结构。
 */
export async function patchPlatformSettings(
  patch: Partial<DockerSettings>,
): Promise<PlatformSettingsResponse> {
  const meRes = await fetch('/api/v1/auth/me', {
    credentials: 'same-origin',
    headers: { Accept: 'application/json' },
  })
  if (!meRes.ok) {
    throw await toApiError(meRes)
  }
  const me = (await meRes.json()) as AuthMeResponse
  if (!me || typeof me.csrfToken !== 'string' || me.csrfToken === '') {
    throw new ApiError(401, 'CSRF_MISSING', '未获取到 CSRF 令牌')
  }

  const res = await fetch('/api/v1/docker/settings', {
    method: 'PATCH',
    credentials: 'same-origin',
    headers: {
      'Content-Type': 'application/json',
      'X-CSRF-Token': me.csrfToken,
      Accept: 'application/json',
    },
    body: JSON.stringify(patch),
  })
  if (!res.ok) {
    throw await toApiError(res)
  }
  return (await res.json()) as PlatformSettingsResponse
}

/** 把任意异常转成可展示的中文/英文错误文本。 */
export function errorMessage(err: unknown): string {
  if (err instanceof ApiError) {
    return err.code ? `${err.message}（${err.code}）` : err.message
  }
  if (err instanceof Error) {
    return err.message
  }
  return String(err)
}
