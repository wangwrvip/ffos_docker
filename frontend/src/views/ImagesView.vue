<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { api, errorMessage, wsURL } from '../api'
import { askConfirm } from '../confirm'
import type { ImagePullMessage, ImageSummary } from '../types'

/** 镜像列表与页面级提示状态。 */
const images = ref<ImageSummary[]>([])
const loading = ref(false)
const error = ref('')
const notice = ref('')
/** 正在删除的镜像 id（同一时间只允许一个删除请求）。 */
const busyId = ref('')
/** 是否正在清理未使用镜像。 */
const pruning = ref(false)

/** 加载镜像列表。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    images.value = await api<ImageSummary[]>('images')
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    loading.value = false
  }
}

/** 字节数格式化为可读单位。 */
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

/** Unix 秒格式化为本地时间；0 表示未知返回 "-"。 */
function formatTime(unixSeconds: number): string {
  if (!unixSeconds || unixSeconds <= 0) return '-'
  const d = new Date(unixSeconds * 1000)
  return Number.isNaN(d.getTime()) ? '-' : d.toLocaleString()
}

// ---------------------------------------------------------------------------
// 镜像拉取：WS /api/images/pull?image=<ref>（progress / done / error 帧）
// ---------------------------------------------------------------------------

const pullRef = ref('')
const pulling = ref(false)
const pullDone = ref(false)
const pullError = ref('')
const pullLines = ref<string[]>([])
/** 进度面板最多保留的行数，避免拉取大量层时 DOM 过大。 */
const MAX_PULL_LINES = 300
let pullWs: WebSocket | null = null

/** 关闭当前拉取 WebSocket 并解绑事件处理器。 */
function closePullSocket(): void {
  const ws = pullWs
  pullWs = null
  if (!ws) return
  ws.onopen = null
  ws.onmessage = null
  ws.onerror = null
  ws.onclose = null
  ws.close()
}

/** 用户取消正在进行的拉取。 */
function cancelPull(): void {
  if (!pulling.value) return
  closePullSocket()
  pulling.value = false
  notice.value = '已取消镜像拉取'
}

/** 开始拉取镜像：建立 WS 并把各进度帧累加到进度文本区。 */
function startPull(): void {
  const ref = pullRef.value.trim()
  pullError.value = ''
  notice.value = ''
  if (ref === '') {
    pullError.value = '请输入镜像引用（例如 nginx:latest）'
    return
  }
  closePullSocket()
  pulling.value = true
  pullDone.value = false
  pullLines.value = []
  // 标记本次连接是否已以 done/error 正常收尾，避免 onclose 覆盖真实错误信息。
  let finished = false

  const ws = new WebSocket(wsURL('images/pull?image=' + encodeURIComponent(ref)))
  pullWs = ws
  ws.onopen = () => {
    if (pullWs === ws) {
      pullLines.value.push(`开始拉取 ${ref}…`)
    }
  }
  ws.onmessage = (ev) => {
    if (pullWs !== ws) return
    let msg: ImagePullMessage
    try {
      msg = JSON.parse(String(ev.data)) as ImagePullMessage
    } catch {
      return
    }
    if (msg.type === 'progress') {
      // 组合状态文本：层 id + 状态 + 进度条文本或 current/total 数值。
      let line = msg.status || ''
      if (msg.id) {
        line = `[${msg.id}] ${line}`
      }
      if (msg.progress) {
        line += ` ${msg.progress}`
      } else if (
        typeof msg.current === 'number' &&
        typeof msg.total === 'number' &&
        msg.total > 0
      ) {
        line += ` (${formatBytes(msg.current)} / ${formatBytes(msg.total)})`
      }
      pullLines.value.push(line.trim() || '…')
      if (pullLines.value.length > MAX_PULL_LINES) {
        pullLines.value.splice(0, pullLines.value.length - MAX_PULL_LINES)
      }
    } else if (msg.type === 'done') {
      finished = true
      pulling.value = false
      pullDone.value = true
      notice.value = `镜像 ${ref} 拉取完成`
      closePullSocket()
      void load()
    } else if (msg.type === 'error') {
      finished = true
      pulling.value = false
      pullError.value = `${msg.message}（${msg.code}）`
      closePullSocket()
    }
  }
  ws.onerror = () => {
    if (pullWs !== ws || finished) return
    finished = true
    pulling.value = false
    pullError.value = '镜像拉取 WebSocket 连接失败'
    closePullSocket()
  }
  ws.onclose = () => {
    if (pullWs !== ws) return
    pullWs = null
    if (!finished) {
      pulling.value = false
      pullError.value = '镜像拉取连接已关闭'
    }
  }
}

// ---------------------------------------------------------------------------
// 镜像删除与清理
// ---------------------------------------------------------------------------

/** 删除镜像：POST /api/images/remove {id}。 */
async function removeImage(img: ImageSummary): Promise<void> {
  if (busyId.value !== '') return
  const label = img.repoTags.length > 0 ? img.repoTags[0] : img.id
  // 应用内确认弹窗替代原生 confirm（sandbox 下原生对话框不可用）。
  if (!(await askConfirm(`确认删除镜像 ${label}？`, { title: '删除镜像', confirmText: '删除', danger: true }))) {
    return
  }
  busyId.value = img.id
  error.value = ''
  notice.value = ''
  try {
    await api('images/remove', { method: 'POST', body: { id: img.id } })
    notice.value = `镜像 ${label} 已删除`
    await load()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    busyId.value = ''
  }
}

/** 清理未使用镜像：POST /api/images/prune {all:true}。 */
async function pruneImages(): Promise<void> {
  if (pruning.value) return
  if (
    !(await askConfirm('确认清理所有未使用镜像（包含无标签与悬空镜像）？', {
      title: '清理未使用镜像',
      confirmText: '清理',
      danger: true,
    }))
  ) {
    return
  }
  pruning.value = true
  error.value = ''
  notice.value = ''
  try {
    const res = await api<{ spaceReclaimed: number }>('images/prune', {
      method: 'POST',
      body: { all: true },
    })
    notice.value = `清理完成，回收空间 ${formatBytes(res.spaceReclaimed)}`
    await load()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    pruning.value = false
  }
}

onMounted(() => {
  void load()
})

onBeforeUnmount(() => {
  // 离开页面时主动关闭拉取连接，避免后台继续占用 WebSocket。
  closePullSocket()
})
</script>

<template>
  <section class="page">
    <header class="page-header">
      <div>
        <h1 class="page-title">镜像</h1>
        <p class="page-subtitle">查看、拉取与清理本机 Docker 镜像</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-secondary" type="button" :disabled="loading" @click="load">刷新</button>
        <button class="btn btn-danger" type="button" :disabled="pruning" @click="pruneImages">
          {{ pruning ? '清理中…' : '清理未使用镜像' }}
        </button>
      </div>
    </header>

    <div v-if="error" class="alert alert-error">{{ error }}</div>
    <div v-if="notice" class="alert alert-success">{{ notice }}</div>

    <form class="card form-card" @submit.prevent="startPull">
      <h2 class="card-title">拉取镜像</h2>
      <div v-if="pullError" class="alert alert-error">{{ pullError }}</div>
      <div class="inline-form">
        <input
          v-model="pullRef"
          class="input"
          type="text"
          placeholder="镜像引用，如 nginx:latest 或 registry.example.com/app:v1"
          :disabled="pulling"
          aria-label="镜像引用"
        />
        <button class="btn btn-primary" type="submit" :disabled="pulling">
          {{ pulling ? '拉取中…' : '拉取' }}
        </button>
        <button v-if="pulling" class="btn btn-secondary" type="button" @click="cancelPull">
          取消
        </button>
      </div>
      <div v-if="pullLines.length > 0 || pullDone" class="pull-progress">
        <div class="muted small">
          {{ pulling ? '拉取进度' : pullDone ? '拉取完成' : '进度' }}
        </div>
        <pre class="log-output">{{ pullLines.join('\n') || '…' }}</pre>
      </div>
    </form>

    <div class="card table-card">
      <div v-if="loading && images.length === 0" class="empty">加载中…</div>
      <div v-else-if="images.length === 0" class="empty">暂无镜像</div>
      <div v-else class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>标签</th>
              <th>镜像 ID</th>
              <th>大小</th>
              <th>创建时间</th>
              <th>使用容器数</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="img in images" :key="img.id">
              <td>
                <template v-if="img.repoTags.length > 0">
                  <div v-for="tag in img.repoTags" :key="tag" class="mono small">{{ tag }}</div>
                </template>
                <span v-else class="muted small">无标签</span>
              </td>
              <td class="mono small">{{ img.id.replace(/^sha256:/, '').slice(0, 12) }}</td>
              <td>{{ formatBytes(img.size) }}</td>
              <td>{{ formatTime(img.created) }}</td>
              <td>{{ img.containers }}</td>
              <td>
                <button
                  class="btn btn-small btn-danger"
                  type="button"
                  :disabled="busyId === img.id"
                  @click="removeImage(img)"
                >
                  删除
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>
  </section>
</template>
