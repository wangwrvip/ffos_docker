<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { api, errorMessage, wsURL } from '../api'
import { panelFromQuery } from '../containerActions'
import type {
  ContainerDetail,
  ContainerStats,
  ExecServerMessage,
  LogServerMessage,
} from '../types'

const route = useRoute()
/** 当前路由中的容器 id 或名称（由 App.vue 的 RouterView key 保证切换容器时重新挂载）。 */
const containerId = computed(() => String(route.params.id))

/** 详情数据与加载状态。 */
const detail = ref<ContainerDetail | null>(null)
const loading = ref(false)
const error = ref('')
/** 组件是否已卸载：用于阻止异步请求返回后继续建立定时器/终端等资源。 */
let disposed = false

/** 加载容器详情。 */
async function loadDetail(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    detail.value = await api<ContainerDetail>(`containers/${encodeURIComponent(containerId.value)}`)
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    loading.value = false
  }
}

// ---------------------------------------------------------------------------
// 日志流：WS /api/containers/{id}/logs?follow=1&tail=500
// ---------------------------------------------------------------------------

/** 日志行数组（渲染时直接拼接为预格式化文本，避免频繁创建超大字符串）。 */
const logLines = ref<string[]>([])
/** 日志面板展示文本。 */
const logText = computed(() => logLines.value.join(''))
const logStatus = ref('未连接')
/** 日志流是否处于活动状态（模板按钮据此切换开始/停止）。 */
const logActive = ref(false)
const logError = ref('')
/** 最多保留的日志行数，防止长时间 follow 占用过多内存。 */
const MAX_LOG_LINES = 2000
let logWs: WebSocket | null = null

/** 关闭当前日志 WebSocket；可先发送 {"type":"close"} 请服务端结束 Docker 日志流。 */
function closeLogSocket(sendClose = true): void {
  const ws = logWs
  logWs = null
  logActive.value = false
  if (!ws) return
  if (sendClose && ws.readyState === WebSocket.OPEN) {
    try {
      ws.send(JSON.stringify({ type: 'close' }))
    } catch {
      // 连接已异常时不关心关闭消息发送结果。
    }
  }
  ws.onopen = null
  ws.onmessage = null
  ws.onerror = null
  ws.onclose = null
  ws.close()
}

/** 停止日志流（用户点击或离开页面时调用）。 */
function stopLogs(): void {
  closeLogSocket(true)
  if (logStatus.value !== '日志流已结束' && logStatus.value !== '错误') {
    logStatus.value = '已停止'
  }
}

/** 开始跟随容器日志：清空旧日志并建立 WebSocket 连接。 */
function startLogs(): void {
  closeLogSocket(true)
  logLines.value = []
  logError.value = ''
  logStatus.value = '连接中…'
  const ws = new WebSocket(
    wsURL(`containers/${encodeURIComponent(containerId.value)}/logs?follow=1&tail=500`),
  )
  logWs = ws
  logActive.value = true
  ws.onopen = () => {
    if (logWs === ws) {
      logStatus.value = '日志流已连接'
    }
  }
  ws.onmessage = (ev) => {
    if (logWs !== ws) return
    let msg: LogServerMessage
    try {
      msg = JSON.parse(String(ev.data)) as LogServerMessage
    } catch {
      return
    }
    if (msg.type === 'log') {
      // 服务端已按行切分（stdout/stderr 合并展示），直接追加一行文本与换行。
      logLines.value.push(`${msg.text}\n`)
      if (logLines.value.length > MAX_LOG_LINES) {
        logLines.value.splice(0, logLines.value.length - MAX_LOG_LINES)
      }
    } else if (msg.type === 'error') {
      logError.value = `${msg.message}（${msg.code}）`
      logStatus.value = '错误'
      closeLogSocket(false)
    } else if (msg.type === 'end') {
      logStatus.value = '日志流已结束'
      closeLogSocket(false)
    }
  }
  ws.onerror = () => {
    if (logWs === ws) {
      // 连接出错后复位活动状态，让界面重新显示「开始日志」按钮以便重连。
      logActive.value = false
      logError.value = '日志 WebSocket 连接失败'
      logStatus.value = '连接错误'
    }
  }
  ws.onclose = () => {
    if (logWs !== ws) return
    logWs = null
    // 无论正常结束还是异常关闭都要复位活动状态，避免按钮停在「停止日志」无法再次开始。
    logActive.value = false
    if (logStatus.value === '连接中…' || logStatus.value === '日志流已连接') {
      logStatus.value = '连接已关闭'
    }
  }
}

// ---------------------------------------------------------------------------
// 终端：POST /api/containers/{id}/exec → WS /api/exec/{execId} + xterm
// ---------------------------------------------------------------------------

/** 终端容器是否已渲染（打开终端后才显示 xterm 挂载点）。 */
const termOpened = ref(false)
const termHost = ref<HTMLDivElement | null>(null)
const termStatus = ref('未启动')
const termError = ref('')
const termRunning = ref(false)
/** 是否正在创建 exec 会话（防止重复点击）。 */
const execStarting = ref(false)
let term: Terminal | null = null
let fitAddon: FitAddon | null = null
let termWs: WebSocket | null = null
let termDataDisposable: { dispose(): void } | null = null
let termResizeDisposable: { dispose(): void } | null = null

/** 关闭终端 WebSocket 并解绑所有事件处理器。 */
function closeTermSocket(sendClose = true): void {
  const ws = termWs
  termWs = null
  if (!ws) return
  if (sendClose && ws.readyState === WebSocket.OPEN) {
    try {
      ws.send(JSON.stringify({ type: 'close' }))
    } catch {
      // 忽略关闭消息发送失败。
    }
  }
  ws.onopen = null
  ws.onmessage = null
  ws.onerror = null
  ws.onclose = null
  ws.close()
}

/** 浏览器窗口尺寸变化时重新 fit 终端，并显式通知服务端新的行列数。 */
function handleWindowResize(): void {
  if (!fitAddon || !term || !termOpened.value) return
  try {
    fitAddon.fit()
    if (termWs && termWs.readyState === WebSocket.OPEN) {
      termWs.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
    }
  } catch {
    // 终端尚未完成挂载时忽略 fit 异常。
  }
}

/** 释放 xterm 实例、事件监听与 WebSocket，供关闭终端与组件卸载使用。 */
function disposeTerminal(): void {
  closeTermSocket(true)
  termDataDisposable?.dispose()
  termDataDisposable = null
  termResizeDisposable?.dispose()
  termResizeDisposable = null
  window.removeEventListener('resize', handleWindowResize)
  if (term) {
    term.dispose()
    term = null
  }
  fitAddon = null
  termOpened.value = false
  termRunning.value = false
}

/** 打开交互终端：先创建 tty exec 会话，再连接 WS 并把输入输出接入 xterm。 */
async function openTerminal(): Promise<void> {
  if (disposed || termRunning.value || execStarting.value) return
  termError.value = ''
  execStarting.value = true
  termStatus.value = '正在创建终端会话…'
  try {
    const created = await api<{ id: string }>(
      `containers/${encodeURIComponent(containerId.value)}/exec`,
      { method: 'POST', body: { cmd: ['/bin/sh'], tty: true } },
    )
    // 请求期间用户可能已离开页面：不再连接 WebSocket/创建终端。
    if (disposed) return

    // 先渲染挂载点，等 DOM 更新后再打开 xterm 并计算初始行列数。
    termOpened.value = true
    await nextTick()
    if (!termHost.value) {
      throw new Error('终端容器未就绪')
    }
    const t = new Terminal({
      cursorBlink: true,
      fontSize: 13,
      convertEol: true,
      scrollback: 2000,
    })
    const fit = new FitAddon()
    t.loadAddon(fit)
    t.open(termHost.value)
    fit.fit()
    term = t
    fitAddon = fit
    termRunning.value = true
    termStatus.value = '正在连接终端…'

    const ws = new WebSocket(wsURL(`exec/${encodeURIComponent(created.id)}`))
    termWs = ws
    // 连接建立后发送当前行列数，保证容器内 shell 的终端尺寸与页面一致。
    const sendResize = () => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'resize', cols: t.cols, rows: t.rows }))
      }
    }

    ws.onopen = () => {
      if (termWs !== ws) return
      termStatus.value = '已连接'
      fit.fit()
      sendResize()
    }
    ws.onmessage = (ev) => {
      if (termWs !== ws) return
      let msg: ExecServerMessage
      try {
        msg = JSON.parse(String(ev.data)) as ExecServerMessage
      } catch {
        return
      }
      if (msg.type === 'output') {
        t.write(msg.data)
      } else if (msg.type === 'error') {
        termError.value = `${msg.message}（${msg.code}）`
        t.write(`\r\n[错误] ${msg.message}\r\n`)
      } else if (msg.type === 'exit') {
        const codeText = typeof msg.code === 'number' ? `，退出码 ${msg.code}` : ''
        termStatus.value = `会话已结束${codeText}`
        // 按协议要求：收到 exit 后关闭 WebSocket、销毁 xterm 并复位终端 UI 状态。
        disposeTerminal()
      }
    }
    ws.onerror = () => {
      if (termWs !== ws) return
      termError.value = '终端 WebSocket 连接失败'
      termStatus.value = '连接错误'
    }
    ws.onclose = () => {
      if (termWs === ws) {
        termWs = null
      }
      if (termRunning.value) {
        termRunning.value = false
        if (termStatus.value === '已连接' || termStatus.value === '正在连接终端…') {
          termStatus.value = '连接已关闭'
        }
      }
    }

    // 键盘输入转发为 input 帧；终端尺寸变化转发为 resize 帧。
    termDataDisposable = t.onData((data) => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'input', data }))
      }
    })
    termResizeDisposable = t.onResize(({ cols, rows }) => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'resize', cols, rows }))
      }
    })
    window.addEventListener('resize', handleWindowResize)
  } catch (err) {
    termError.value = errorMessage(err)
    termStatus.value = '创建终端失败'
    disposeTerminal()
  } finally {
    execStarting.value = false
  }
}

// ---------------------------------------------------------------------------
// 资源统计：每 2s 轮询 GET /api/containers/{id}/stats
// ---------------------------------------------------------------------------

const stats = ref<ContainerStats | null>(null)
const statsError = ref('')
const statsRunning = ref(false)
let statsTimer: number | null = null
let statsBusy = false

/** 单次统计请求；轮询请求未返回时跳过本轮，避免堆积。 */
async function pollStats(): Promise<void> {
  if (statsBusy) return
  statsBusy = true
  try {
    stats.value = await api<ContainerStats>(
      `containers/${encodeURIComponent(containerId.value)}/stats`,
    )
    statsError.value = ''
  } catch (err) {
    statsError.value = errorMessage(err)
    // 出错后停止轮询，由用户手动重新开始，避免持续发送失败请求。
    stopStats()
  } finally {
    statsBusy = false
  }
}

/** 启动每 2 秒一次的统计轮询。 */
function startStats(): void {
  if (disposed || statsRunning.value) return
  statsError.value = ''
  statsRunning.value = true
  void pollStats()
  statsTimer = window.setInterval(() => {
    void pollStats()
  }, 2000)
}

/** 停止统计轮询并清理定时器。 */
function stopStats(): void {
  statsRunning.value = false
  if (statsTimer !== null) {
    window.clearInterval(statsTimer)
    statsTimer = null
  }
}

/** 字节数格式化为可读单位（B/KiB/MiB/GiB/TiB）。 */
function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let value = n
  let idx = 0
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024
    idx += 1
  }
  return `${idx === 0 ? value : value.toFixed(2)} ${units[idx]}`
}

/** RFC3339 时间文本转为本地时间；零值/空值返回 "-"。 */
function formatTime(value: string): string {
  if (!value || value.startsWith('0001-01-01')) return '-'
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? value : d.toLocaleString()
}

/** 格式化百分比保留两位小数。 */
function formatPercent(value: number): string {
  return Number.isFinite(value) ? `${value.toFixed(2)}%` : '-'
}

onMounted(async () => {
  // 列表「Shell/日志」入口通过 ?panel=terminal|logs 要求自动打开对应面板；未知值忽略。
  const panel = panelFromQuery(route.query.panel)
  await loadDetail()
  if (disposed || !detail.value) return
  if (panel === 'terminal') {
    if (detail.value.state.running) {
      // 运行中才自动创建 exec 终端；已停止容器不发起注定失败的 Docker exec 请求。
      await openTerminal()
    } else {
      termStatus.value = '容器未运行，无法自动打开终端'
    }
  } else if (panel === 'logs') {
    startLogs()
  }
  // 运行中的容器进入详情后自动开始统计轮询；已停止容器由用户手动开启。
  // 若加载详情期间已离开页面则不再启动轮询，避免定时器泄漏。
  if (!disposed && detail.value.state.running) {
    startStats()
  }
})

onBeforeUnmount(() => {
  // 离开页面时关闭所有长连接/终端与定时器，避免资源泄漏。
  disposed = true
  closeLogSocket(true)
  disposeTerminal()
  stopStats()
})
</script>

<template>
  <section class="page">
    <header class="page-header">
      <div>
        <RouterLink class="link back-link" to="/containers">← 返回容器列表</RouterLink>
        <h1 class="page-title">{{ detail ? detail.name : '容器详情' }}</h1>
        <p v-if="detail" class="page-subtitle mono">{{ detail.id }}</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-secondary" type="button" :disabled="loading" @click="loadDetail">
          刷新
        </button>
      </div>
    </header>

    <div v-if="error" class="alert alert-error">{{ error }}</div>
    <div v-if="loading && !detail" class="card empty">加载中…</div>

    <template v-if="detail">
      <div class="card">
        <h2 class="card-title">基本信息</h2>
        <dl class="info-grid">
          <div class="info-item">
            <dt>状态</dt>
            <dd>
              <span :class="detail.state.running ? 'badge badge-running' : 'badge badge-exited'">
                {{ detail.state.status }}
              </span>
            </dd>
          </div>
          <div class="info-item">
            <dt>退出码</dt>
            <dd>{{ detail.state.exitCode }}</dd>
          </div>
          <div class="info-item">
            <dt>镜像</dt>
            <dd class="mono">{{ detail.image }}</dd>
          </div>
          <div class="info-item">
            <dt>镜像 ID</dt>
            <dd class="mono small">{{ detail.imageId }}</dd>
          </div>
          <div class="info-item">
            <dt>创建时间</dt>
            <dd>{{ formatTime(detail.created) }}</dd>
          </div>
          <div class="info-item">
            <dt>启动时间</dt>
            <dd>{{ formatTime(detail.state.startedAt) }}</dd>
          </div>
          <div class="info-item">
            <dt>结束时间</dt>
            <dd>{{ formatTime(detail.state.finishedAt) }}</dd>
          </div>
          <div class="info-item">
            <dt>启动命令</dt>
            <dd class="mono small">{{ detail.config.cmd.join(' ') || '-' }}</dd>
          </div>
          <div class="info-item">
            <dt>入口点</dt>
            <dd class="mono small">{{ detail.config.entrypoint.join(' ') || '-' }}</dd>
          </div>
        </dl>
      </div>

      <div class="detail-columns">
        <div class="card">
          <h2 class="card-title">环境变量</h2>
          <pre v-if="detail.config.env.length" class="code-block">{{ detail.config.env.join('\n') }}</pre>
          <div v-else class="empty">无环境变量</div>
        </div>

        <div class="card">
          <h2 class="card-title">标签</h2>
          <pre v-if="Object.keys(detail.config.labels).length" class="code-block">{{
            Object.entries(detail.config.labels)
              .map(([k, v]) => `${k}=${v}`)
              .join('\n')
          }}</pre>
          <div v-else class="empty">无标签</div>
        </div>
      </div>

      <div class="card table-card">
        <h2 class="card-title">挂载</h2>
        <div v-if="detail.mounts.length === 0" class="empty">无挂载</div>
        <div v-else class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th>宿主机路径</th>
                <th>容器路径</th>
                <th>模式</th>
                <th>读写</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="(m, idx) in detail.mounts" :key="idx">
                <td class="mono small">{{ m.source }}</td>
                <td class="mono small">{{ m.destination }}</td>
                <td class="mono small">{{ m.mode }}</td>
                <td>{{ m.rw ? '读写' : '只读' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <div class="card table-card">
        <h2 class="card-title">网络</h2>
        <div v-if="detail.networks.length === 0" class="empty">未接入网络</div>
        <div v-else class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th>网络名称</th>
                <th>IP 地址</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="n in detail.networks" :key="n.name">
                <td>{{ n.name }}</td>
                <td class="mono small">{{ n.ipAddress || '-' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- 日志流面板 -->
      <div class="card">
        <div class="card-head">
          <h2 class="card-title">日志</h2>
          <div class="row-actions">
            <span class="muted small">{{ logStatus }}</span>
            <button
              v-if="!logActive"
              class="btn btn-small btn-primary"
              type="button"
              @click="startLogs"
            >
              开始日志
            </button>
            <button v-else class="btn btn-small btn-secondary" type="button" @click="stopLogs">
              停止日志
            </button>
          </div>
        </div>
        <div v-if="logError" class="alert alert-error">{{ logError }}</div>
        <pre class="log-output">{{ logText || '暂无日志，点击「开始日志」跟随输出。' }}</pre>
      </div>

      <!-- 交互终端面板 -->
      <div class="card">
        <div class="card-head">
          <h2 class="card-title">终端</h2>
          <div class="row-actions">
            <span class="muted small">{{ termStatus }}</span>
            <button
              v-if="!termOpened"
              class="btn btn-small btn-primary"
              type="button"
              :disabled="execStarting"
              @click="openTerminal"
            >
              {{ execStarting ? '创建中…' : '打开终端' }}
            </button>
            <button v-else class="btn btn-small btn-secondary" type="button" @click="disposeTerminal">
              关闭终端
            </button>
          </div>
        </div>
        <div v-if="termError" class="alert alert-error">{{ termError }}</div>
        <!-- xterm 挂载容器：仅在打开终端后渲染 -->
        <div v-if="termOpened" ref="termHost" class="terminal-host"></div>
        <div v-else class="empty">终端会在容器内启动 /bin/sh（tty 模式）。</div>
      </div>

      <!-- 资源统计面板 -->
      <div class="card">
        <div class="card-head">
          <h2 class="card-title">资源统计</h2>
          <div class="row-actions">
            <span class="muted small">{{ statsRunning ? '每 2 秒刷新' : '已停止' }}</span>
            <button
              v-if="!statsRunning"
              class="btn btn-small btn-primary"
              type="button"
              @click="startStats"
            >
              开始统计
            </button>
            <button v-else class="btn btn-small btn-secondary" type="button" @click="stopStats">
              停止统计
            </button>
          </div>
        </div>
        <div v-if="statsError" class="alert alert-error">{{ statsError }}</div>
        <dl v-if="stats" class="stats-grid">
          <div class="stat-item">
            <dt>CPU</dt>
            <dd>{{ formatPercent(stats.cpuPercent) }}</dd>
          </div>
          <div class="stat-item">
            <dt>内存</dt>
            <dd>
              {{ formatBytes(stats.memoryUsage) }} / {{ formatBytes(stats.memoryLimit) }}
              <span class="muted small">({{ formatPercent(stats.memoryPercent) }})</span>
            </dd>
          </div>
          <div class="stat-item">
            <dt>网络 RX / TX</dt>
            <dd>{{ formatBytes(stats.networkRx) }} / {{ formatBytes(stats.networkTx) }}</dd>
          </div>
          <div class="stat-item">
            <dt>块 IO 读 / 写</dt>
            <dd>{{ formatBytes(stats.blockRead) }} / {{ formatBytes(stats.blockWrite) }}</dd>
          </div>
          <div class="stat-item">
            <dt>进程数（PIDs）</dt>
            <dd>{{ stats.pids }}</dd>
          </div>
        </dl>
        <div v-else class="empty">暂无统计数据</div>
      </div>
    </template>
  </section>
</template>
