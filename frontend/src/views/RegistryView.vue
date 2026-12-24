<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { api, apiURL, errorMessage, wsURL } from '../api'
import { formatBytes, formatTime } from '../format'
import type {
  ImagePullMessage,
  RegistryRepo,
  RegistrySearchResult,
  RegistryTag,
  RegistryTagsResult,
} from '../types'

/** 仓库搜索每页条数（与后端默认一致）。 */
const PAGE_SIZE = 20
/** 标签列表每页条数（与后端默认一致）。 */
const TAG_PAGE_SIZE = 50
/** 进度面板最多保留的行数，避免拉取大量层时 DOM 过大。 */
const MAX_PULL_LINES = 300

// ---------------------------------------------------------------------------
// Docker Hub 仓库搜索
// ---------------------------------------------------------------------------

/** 搜索输入框内容与最近一次成功搜索的关键词。 */
const query = ref('')
const lastQuery = ref('')
const repos = ref<RegistryRepo[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(false)
/** 是否至少成功执行过一次搜索（区分初始提示与空结果提示）。 */
const searched = ref(false)
const error = ref('')
const notice = ref('')
/** 图标加载失败的仓库集合：失败时回退显示首字母图标。 */
const logoFailed = ref<Record<string, boolean>>({})

/** 本应用图标接口的相对路径 URL（经 ffos 网关转发到后端代理拉取仓库图标）。 */
function logoURL(repository: string): string {
  return apiURL(`registry/logo?repository=${encodeURIComponent(repository)}`).toString()
}

/** 标记仓库图标加载失败，触发首字母占位图回退。 */
function markLogoFailed(repository: string): void {
  logoFailed.value = { ...logoFailed.value, [repository]: true }
}

/** 搜索总页数（至少为 1，便于分页按钮显示）。 */
const totalPages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))

/** 执行仓库搜索并更新列表；关键词为空时请求 Docker Hub 默认推荐排序的热门列表。 */
async function search(targetPage = 1): Promise<void> {
  const q = query.value.trim()
  if (q.length > 128) {
    error.value = '搜索关键词不能超过 128 个字符'
    return
  }
  loading.value = true
  error.value = ''
  notice.value = ''
  try {
    const keywordParam = q === '' ? '' : `&q=${encodeURIComponent(q)}`
    const res = await api<RegistrySearchResult>(
      `registry/search?page=${targetPage}&pageSize=${PAGE_SIZE}${keywordParam}`,
    )
    repos.value = res.results ?? []
    total.value = res.total
    page.value = res.page
    lastQuery.value = q
    searched.value = true
    logoFailed.value = {}
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    loading.value = false
  }
}

/** 切换搜索结果页码。 */
function goPage(target: number): void {
  if (loading.value || target < 1 || target > totalPages.value) return
  void search(target)
}

// ---------------------------------------------------------------------------
// 仓库标签弹窗
// ---------------------------------------------------------------------------

const tagOpen = ref(false)
const activeRepo = ref<RegistryRepo | null>(null)
const tags = ref<RegistryTag[]>([])
const tagTotal = ref(0)
const tagPage = ref(1)
const tagLoading = ref(false)
const tagError = ref('')
/** 标签请求序号：关闭弹窗或重新请求后，忽略过期的异步响应。 */
let tagRequestSeq = 0

/** 标签总页数（至少为 1）。 */
const tagTotalPages = computed(() => Math.max(1, Math.ceil(tagTotal.value / TAG_PAGE_SIZE)))

/** 加载指定仓库的标签页。 */
async function loadTags(repo: RegistryRepo, targetPage = 1): Promise<void> {
  const seq = ++tagRequestSeq
  tagLoading.value = true
  tagError.value = ''
  try {
    const res = await api<RegistryTagsResult>(
      `registry/tags?repository=${encodeURIComponent(repo.name)}&page=${targetPage}&pageSize=${TAG_PAGE_SIZE}`,
    )
    if (seq !== tagRequestSeq) return
    tags.value = res.results ?? []
    tagTotal.value = res.total
    tagPage.value = res.page
  } catch (err) {
    if (seq !== tagRequestSeq) return
    tags.value = []
    tagTotal.value = 0
    tagError.value = errorMessage(err)
  } finally {
    if (seq === tagRequestSeq) {
      tagLoading.value = false
    }
  }
}

/** 打开仓库标签弹窗并加载第一页标签。 */
function openTags(repo: RegistryRepo): void {
  activeRepo.value = repo
  tags.value = []
  tagTotal.value = 0
  tagPage.value = 1
  tagError.value = ''
  tagOpen.value = true
  void loadTags(repo, 1)
}

/** 关闭标签弹窗并取消尚未返回的标签请求效果。 */
function closeTags(): void {
  tagRequestSeq += 1
  tagLoading.value = false
  tagOpen.value = false
  activeRepo.value = null
  tags.value = []
  tagTotal.value = 0
  tagError.value = ''
}

/** 切换标签分页。 */
function goTagPage(target: number): void {
  const repo = activeRepo.value
  if (!repo || tagLoading.value || target < 1 || target > tagTotalPages.value) return
  void loadTags(repo, target)
}

/** 选择标签后关闭弹窗并触发拉取。 */
function pullFromModal(tag: RegistryTag): void {
  const repo = activeRepo.value
  if (!repo) return
  const imageRef = `${repo.name}:${tag.name}`
  closeTags()
  startPull(imageRef)
}

// ---------------------------------------------------------------------------
// 镜像拉取：WS /api/images/pull?image=<ref>（复用现有进度协议）
// ---------------------------------------------------------------------------

const pullRef = ref('')
const pulling = ref(false)
const pullDone = ref(false)
const pullError = ref('')
const pullLines = ref<string[]>([])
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

/** 开始拉取镜像并展示进度。 */
function startPull(imageRef: string): void {
  closePullSocket()
  pullRef.value = imageRef
  pulling.value = true
  pullDone.value = false
  pullError.value = ''
  pullLines.value = []
  notice.value = ''
  // 标记本次连接是否已以 done/error 正常收尾，避免 onclose 覆盖真实错误信息。
  let finished = false

  const ws = new WebSocket(wsURL('images/pull?image=' + encodeURIComponent(imageRef)))
  pullWs = ws
  ws.onopen = () => {
    if (pullWs === ws) {
      pullLines.value.push(`开始拉取 ${imageRef}…`)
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
      notice.value = `镜像 ${imageRef} 拉取完成`
      closePullSocket()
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

/** 弹窗可见时按 Escape 关闭；捕获阶段阻止宿主 iframe 同时处理。 */
function handleKeydown(event: KeyboardEvent): void {
  if (!tagOpen.value) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    closeTags()
  }
}

onMounted(() => {
  window.addEventListener('keydown', handleKeydown, true)
  // 页面打开即加载默认热门列表（Docker Hub 默认推荐排序），无需先输入关键词。
  void search(1)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown, true)
  closePullSocket()
})
</script>

<template>
  <section class="page">
    <header class="page-header">
      <div>
        <h1 class="page-title">镜像仓库</h1>
        <p class="page-subtitle">搜索 Docker Hub 公开镜像仓库，选择标签后拉取到本机</p>
      </div>
    </header>

    <div v-if="error" class="alert alert-error">{{ error }}</div>
    <div v-if="notice" class="alert alert-success">{{ notice }}</div>

    <form class="card form-card" @submit.prevent="search(1)">
      <div class="inline-form">
        <input
          v-model="query"
          class="input"
          type="text"
          placeholder="输入镜像关键词，例如 nginx、redis；留空显示热门镜像"
          :disabled="loading"
          aria-label="镜像仓库搜索关键词"
        />
        <button class="btn btn-primary" type="submit" :disabled="loading">
          {{ loading ? '加载中…' : '搜索' }}
        </button>
      </div>
      <p class="muted small">数据来自 Docker Hub 公开仓库；不输入关键词时展示 Docker Hub 默认推荐排序的热门镜像，公开镜像无需登录即可拉取。</p>
    </form>

    <div v-if="pulling || pullDone || pullLines.length > 0 || pullError" class="card">
      <div class="card-head">
        <h2 class="card-title">拉取 {{ pullRef }}</h2>
        <div class="page-actions">
          <RouterLink v-if="pullDone" class="link" to="/images">查看本地镜像</RouterLink>
          <button v-if="pulling" class="btn btn-secondary btn-small" type="button" @click="cancelPull">
            取消
          </button>
        </div>
      </div>
      <div v-if="pullError" class="alert alert-error">{{ pullError }}</div>
      <pre class="log-output">{{ pullLines.join('\n') || '正在连接…' }}</pre>
    </div>

    <div class="card table-card">
      <div v-if="loading" class="empty">加载中…</div>
      <div v-else-if="!searched" class="empty">正在加载镜像仓库…</div>
      <div v-else-if="repos.length === 0" class="empty">未找到匹配的镜像仓库</div>
      <template v-else>
        <div class="card-head">
          <div class="muted small">
            <template v-if="lastQuery">关键词「{{ lastQuery }}」共 {{ total.toLocaleString() }} 个仓库</template>
            <template v-else>热门镜像（Docker Hub 推荐）共 {{ total.toLocaleString() }} 个仓库</template>
          </div>
          <div class="page-actions">
            <button
              class="btn btn-secondary btn-small"
              type="button"
              :disabled="loading || page <= 1"
              @click="goPage(page - 1)"
            >
              上一页
            </button>
            <span class="muted small">{{ page }} / {{ totalPages }}</span>
            <button
              class="btn btn-secondary btn-small"
              type="button"
              :disabled="loading || page >= totalPages"
              @click="goPage(page + 1)"
            >
              下一页
            </button>
          </div>
        </div>
        <div class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th>镜像仓库</th>
                <th>简介</th>
                <th>星标</th>
                <th>拉取数</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="repo in repos" :key="repo.name">
                <td>
                  <div class="registry-repo-name">
                    <img
                      v-if="!logoFailed[repo.name]"
                      class="registry-logo"
                      :src="logoURL(repo.name)"
                      :alt="`${repo.name} 图标`"
                      width="32"
                      height="32"
                      loading="lazy"
                      @error="markLogoFailed(repo.name)"
                    />
                    <span v-else class="registry-avatar" aria-hidden="true">
                      {{ repo.name.slice(0, 1).toUpperCase() }}
                    </span>
                    <div class="registry-name-cell">
                      <span class="mono small">{{ repo.name }}</span>
                      <div class="registry-badges">
                        <span v-if="repo.official" class="badge badge-created">官方</span>
                        <span v-if="repo.automated" class="badge badge-muted">自动化</span>
                      </div>
                    </div>
                  </div>
                </td>
                <td class="small">{{ repo.shortDescription || '—' }}</td>
                <td>{{ repo.stars.toLocaleString() }}</td>
                <td>{{ repo.pulls.toLocaleString() }}</td>
                <td>
                  <button
                    class="btn btn-primary btn-small"
                    type="button"
                    @click="openTags(repo)"
                  >
                    选择标签 / 拉取
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </template>
    </div>

    <div v-if="tagOpen" class="registry-overlay" @click.self="closeTags">
      <div
        class="registry-modal"
        role="dialog"
        aria-modal="true"
        :aria-label="`选择标签 ${activeRepo?.name ?? ''}`"
      >
        <div class="card-head">
          <h2 class="card-title">{{ activeRepo?.name }} 标签</h2>
          <button class="btn btn-secondary btn-small" type="button" @click="closeTags">
            关闭
          </button>
        </div>
        <div v-if="tagError" class="alert alert-error">{{ tagError }}</div>
        <div v-if="tagLoading" class="empty">加载标签中…</div>
        <div v-else-if="tags.length === 0 && !tagError" class="empty">该仓库暂无标签</div>
        <template v-else>
          <div class="card-head">
            <div class="muted small">共 {{ tagTotal.toLocaleString() }} 个标签</div>
            <div class="page-actions">
              <button
                class="btn btn-secondary btn-small"
                type="button"
                :disabled="tagLoading || tagPage <= 1"
                @click="goTagPage(tagPage - 1)"
              >
                上一页
              </button>
              <span class="muted small">{{ tagPage }} / {{ tagTotalPages }}</span>
              <button
                class="btn btn-secondary btn-small"
                type="button"
                :disabled="tagLoading || tagPage >= tagTotalPages"
                @click="goTagPage(tagPage + 1)"
              >
                下一页
              </button>
            </div>
          </div>
          <div class="table-wrap">
            <table class="table">
              <thead>
                <tr>
                  <th>标签</th>
                  <th>大小</th>
                  <th>更新时间</th>
                  <th>摘要</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="tag in tags" :key="tag.name">
                  <td class="mono small">{{ tag.name }}</td>
                  <td>{{ formatBytes(tag.size) }}</td>
                  <td>{{ formatTime(tag.updatedAt) }}</td>
                  <td class="mono small" :title="tag.digest">
                    {{ tag.digest ? tag.digest.replace(/^sha256:/, '').slice(0, 12) : '—' }}
                  </td>
                  <td>
                    <button
                      class="btn btn-primary btn-small"
                      type="button"
                      @click="pullFromModal(tag)"
                    >
                      拉取
                    </button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>
      </div>
    </div>
  </section>
</template>

<style scoped>
/* 仓库名与徽标组合，避免长仓库名挤破单元格。 */
.registry-repo-name {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.registry-avatar,
.registry-logo {
  width: 32px;
  height: 32px;
  flex: 0 0 32px;
  border-radius: 6px;
}

.registry-avatar {
  background: var(--primary);
  color: #fff;
  font-size: 13px;
  font-weight: 700;
  display: inline-flex;
  align-items: center;
  justify-content: center;
}

/* 仓库图标来自后端代理的 Docker Hub logo；object-fit 保证不同比例图标不变形。 */
.registry-logo {
  object-fit: contain;
  background: var(--surface-2);
  border: 1px solid var(--border);
  padding: 2px;
  box-sizing: border-box;
}

.registry-name-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.registry-badges {
  display: flex;
  gap: 4px;
  flex-wrap: wrap;
}

/* 标签弹窗使用独立遮罩样式，层级低于全局确认弹窗。 */
.registry-overlay {
  position: fixed;
  inset: 0;
  z-index: 900;
  background: rgba(15, 23, 42, 0.55);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
}

.registry-modal {
  width: min(920px, 100%);
  max-height: min(80vh, 720px);
  overflow: auto;
  background: var(--surface);
  color: var(--text);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.35);
  padding: 16px 18px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}
</style>
