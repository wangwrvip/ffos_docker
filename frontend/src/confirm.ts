// 应用内确认弹窗状态与 API。
// ffos 桌面 iframe 的 sandbox 不包含 allow-modals，浏览器会禁用原生 alert/confirm/prompt
// （原生 confirm 恒返回 false）。因此所有需要确认的操作统一改用本模块提供的
// askConfirm()，由 App.vue 中挂载的 ConfirmDialog 组件渲染。
import { reactive } from 'vue'

/** 确认框可选项：标题、按钮文案与是否使用危险按钮样式。 */
export interface ConfirmOptions {
  /** 弹窗标题；缺省为「请确认」。 */
  title?: string
  /** 确认按钮文案；缺省为「确定」。 */
  confirmText?: string
  /** 取消按钮文案；缺省为「取消」。 */
  cancelText?: string
  /** 为 true 时确认按钮使用危险样式（用于删除/清理等破坏性操作）。 */
  danger?: boolean
}

/** 全局确认框状态（单例），由 ConfirmDialog 组件响应式渲染。 */
export interface ConfirmState {
  /** 是否显示确认框。 */
  visible: boolean
  /** 确认正文。 */
  message: string
  /** 标题。 */
  title: string
  /** 确认按钮文案。 */
  confirmText: string
  /** 取消按钮文案。 */
  cancelText: string
  /** 确认按钮是否使用危险样式。 */
  danger: boolean
}

/** 响应式确认框状态初始值。 */
export const confirmState = reactive<ConfirmState>({
  visible: false,
  message: '',
  title: '请确认',
  confirmText: '确定',
  cancelText: '取消',
  danger: false,
})

/** 当前未决确认请求的 Promise resolve；null 表示没有未决请求。 */
let pendingResolve: ((ok: boolean) => void) | null = null

/** 结束当前未决请求（若有）并清空引用，保证同一请求只结算一次。 */
function settlePending(ok: boolean): void {
  const resolve = pendingResolve
  pendingResolve = null
  resolve?.(ok)
}

/**
 * 弹出应用内确认框并等待用户选择。
 * 若已有未决确认请求，旧请求会先以 false 结束，避免 Promise 永久悬挂。
 * @param message 确认正文
 * @param options 标题、按钮文案与危险样式
 * @returns 用户确认返回 true；取消、ESC 或点击遮罩返回 false
 */
export function askConfirm(message: string, options: ConfirmOptions = {}): Promise<boolean> {
  settlePending(false)
  confirmState.message = message
  confirmState.title = options.title ?? '请确认'
  confirmState.confirmText = options.confirmText ?? '确定'
  confirmState.cancelText = options.cancelText ?? '取消'
  confirmState.danger = options.danger ?? false
  confirmState.visible = true
  return new Promise<boolean>((resolve) => {
    pendingResolve = resolve
  })
}

/**
 * 结束当前确认请求并关闭确认框。
 * 重复调用安全：首次结算后再次调用不再影响状态或 Promise。
 * @param ok true 表示确认，false 表示取消
 */
export function resolveConfirm(ok: boolean): void {
  if (!confirmState.visible && pendingResolve === null) return
  confirmState.visible = false
  settlePending(ok)
}

/** 仅供测试使用：把确认框状态与未决请求复位到初始值。 */
export function resetConfirmState(): void {
  settlePending(false)
  confirmState.visible = false
  confirmState.message = ''
  confirmState.title = '请确认'
  confirmState.confirmText = '确定'
  confirmState.cancelText = '取消'
  confirmState.danger = false
}
