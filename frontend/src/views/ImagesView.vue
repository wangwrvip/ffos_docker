<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { api, errorMessage, wsURL } from '../api'
import { formatBytes, formatTime } from '../format'
import { askConfirm } from '../confirm'
import ContainerRunDialog from '../components/ContainerRunDialog.vue'
import type { ImagePullMessage, ImageSummary } from '../types'

/** 镜像列表与页面级提示状态。 */
const images = ref<ImageSummary[]>([])
const loading = ref(false)
const error = ref('')
const notice = ref('')
/** 正在删除的镜像 id（同一时间只允许一个删除请求）。 */
const busyId = ref('')
/** 当前清理模式：'' 空闲，'dangling' 仅清理悬空镜像，'all' 清理所有未使用镜像。 */
const pruneMode = ref<'' | 'dangling' | 'all'>('')

/** 运行镜像弹窗的当前镜像与可选标签；null 表示弹窗关闭。 */
const runTarget = ref<{ image: string; options: string[]; imageId: string } | null>(null)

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

/** 清理镜像：POST /api/images/prune {all}。
 * all=false 仅清理悬空镜像；all=true 清理所有未被容器使用的镜像（含带标签镜像）。 */
async function pruneImages(all: boolean): Promise<void> {
  if (pruneMode.value !== '') return
  const title = all ? '清理所有未使用镜像' : '清理悬空镜像'
  const message = all
    ? '确认清理所有未被容器使用的镜像？这会同时删除有标签但无容器引用的镜像。'
    : '确认清理所有悬空镜像（无标签且未被使用的镜像）？'
  if (
    !(await askConfirm(message, {
      title,
      confirmText: '清理',
      danger: true,
    }))
  ) {
    return
  }
  pruneMode.value = all ? 'all' : 'dangling'
  error.value = ''
  notice.value = ''
  try {
    const res = await api<{ spaceReclaimed: number }>('images/prune', {
      method: 'POST',
      body: { all },
    })
    notice.value = `已${all ? '清理所有未使用镜像' : '清理悬空镜像'}，回收空间 ${formatBytes(res.spaceReclaimed)}`
    await load()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    pruneMode.value = ''
  }
}

// ---------------------------------------------------------------------------
// 运行镜像：弹窗收集参数 → POST /api/containers → 可选 POST .../start
// ---------------------------------------------------------------------------

/** 打开指定本地镜像的运行弹窗：有标签时使用标签，悬空镜像退回完整镜像 ID。 */
function openRun(img: ImageSummary): void {
  const options = img.repoTags.length > 0 ? [...img.repoTags] : [img.id]
  runTarget.value = { image: options[0], options, imageId: img.id }
}

/** 关闭运行弹窗。 */
function closeRun(): void {
  runTarget.value = null
}

/** 运行结果回调：关闭弹窗、提示创建/启动结果并刷新镜像列表（容器计数会变化）。 */
function handleRunCreated(result: {
  id: string
  name: string
  started: boolean
  startError?: string
}): void {
  runTarget.value = null
  error.value = ''
  notice.value = ''
  const shortID = result.id.slice(0, 12)
  if (result.startError) {
    // 容器已创建但启动失败时保留容器，明确告知用户原因并刷新列表。
    error.value = `容器 ${result.name} 已创建（${shortID}），但启动失败：${result.startError}`
  } else if (result.started) {
    notice.value = `容器 ${result.name} 已创建并启动（${shortID}）`
  } else {
    notice.value = `容器 ${result.name} 已创建（${shortID}），可在容器页启动`
  }
  void load()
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
        <button
          class="btn btn-secondary"
          type="button"
          :disabled="pruneMode !== ''"
          @click="pruneImages(false)"
        >
          {{ pruneMode === 'dangling' ? '清理中…' : '清理悬空镜像' }}
        </button>
        <button
          class="btn btn-danger"
          type="button"
          :disabled="pruneMode !== ''"
          @click="pruneImages(true)"
        >
          {{ pruneMode === 'all' ? '清理中…' : '清理所有未使用镜像' }}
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
                <div class="row-actions">
                  <button
                    class="btn btn-small btn-primary"
                    type="button"
                    @click="openRun(img)"
                  >
                    运行
                  </button>
                  <button
                    class="btn btn-small btn-danger"
                    type="button"
                    :disabled="busyId === img.id"
                    @click="removeImage(img)"
                  >
                    删除
                  </button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <ContainerRunDialog
      v-if="runTarget"
      :key="runTarget.image"
      :image="runTarget.image"
      :image-options="runTarget.options"
      :image-id="runTarget.imageId"
      @close="closeRun"
      @created="handleRunCreated"
    />
  </section>
</template>
