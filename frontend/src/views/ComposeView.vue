<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { api, errorMessage, wsURL } from '../api'
import { askConfirm } from '../confirm'
import type { ComposeProject, ComposeResult, LogServerMessage } from '../types'

/** 支持的 Compose 动作，与后端 composeActionArgs 的白名单一致。 */
type ComposeAction = 'up' | 'down' | 'stop' | 'start' | 'restart' | 'build'

/** 动作按钮元数据：动作名 + 中文提示（悬停说明）。 */
const composeActions: Array<{ action: ComposeAction; hint: string }> = [
  { action: 'up', hint: '创建并后台启动项目容器（up -d）' },
  { action: 'down', hint: '停止并移除项目容器' },
  { action: 'stop', hint: '停止项目容器' },
  { action: 'start', hint: '启动已有项目容器' },
  { action: 'restart', hint: '重启项目容器' },
  { action: 'build', hint: '构建项目镜像' },
]

/** 项目列表与页面级提示状态。 */
const projects = ref<ComposeProject[]>([])
const loading = ref(false)
const error = ref('')
const notice = ref('')
/** 每个项目正在执行的动作（项目名 → 动作/delete），用于禁用该项目的全部操作按钮。 */
const actionBusy = reactive<Record<string, string>>({})

/** 最近一次动作/删除的执行结果（含错误信息）。 */
const result = ref<{
  project: string
  action: string
  data?: ComposeResult
  error?: string
} | null>(null)

/** 新建/编辑表单状态。 */
const showForm = ref(false)
const editMode = ref(false)
const formName = ref('')
const formYaml = ref('')
const formError = ref('')
const saving = ref(false)
/**
 * 本次会话内保存过的 YAML 草稿（项目名 → 内容）：
 * 后端不提供读取已有 compose 文件内容的接口，编辑时只能回填本会话保存过的草稿。
 */
const draftYaml = reactive<Record<string, string>>({})

/** 加载 Compose 项目列表。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    projects.value = await api<ComposeProject[]>('compose')
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    loading.value = false
  }
}

/** 打开新建项目表单。 */
function openCreate(): void {
  editMode.value = false
  formName.value = ''
  formYaml.value = ''
  formError.value = ''
  showForm.value = true
}

/** 打开编辑/覆盖保存表单：回填项目名与本会话草稿（若存在）。 */
function openEdit(p: ComposeProject): void {
  editMode.value = true
  formName.value = p.name
  formYaml.value = draftYaml[p.name] ?? ''
  formError.value = ''
  showForm.value = true
}

/** 关闭表单并清除错误提示。 */
function closeForm(): void {
  showForm.value = false
  formError.value = ''
}

/** 保存项目配置：POST /api/compose {name, composeFile}。 */
async function saveProject(): Promise<void> {
  formError.value = ''
  error.value = ''
  notice.value = ''
  const name = formName.value.trim()
  const yaml = formYaml.value
  if (name === '') {
    formError.value = '请输入项目名'
    return
  }
  if (yaml.trim() === '') {
    formError.value = '请输入 docker-compose.yml 内容'
    return
  }
  saving.value = true
  try {
    const res = await api<{ name: string; composeFile: string }>('compose', {
      method: 'POST',
      body: { name, composeFile: yaml },
    })
    draftYaml[res.name] = yaml
    notice.value = `项目 ${res.name} 已保存（${res.composeFile}）`
    showForm.value = false
    await load()
  } catch (err) {
    formError.value = errorMessage(err)
  } finally {
    saving.value = false
  }
}

/** 对 managed 项目执行指定 Compose 动作并展示退出码与输出。 */
async function runAction(p: ComposeProject, action: ComposeAction): Promise<void> {
  if (!p.managed || actionBusy[p.name]) return
  actionBusy[p.name] = action
  error.value = ''
  notice.value = ''
  result.value = null
  try {
    const data = await api<ComposeResult>(
      `compose/${encodeURIComponent(p.name)}/${action}`,
      { method: 'POST' },
    )
    result.value = { project: p.name, action, data }
    // 动作可能改变容器状态/数量，刷新列表。
    await load()
  } catch (err) {
    result.value = { project: p.name, action, error: errorMessage(err) }
  } finally {
    delete actionBusy[p.name]
  }
}

/** 删除 managed 项目：DELETE /api/compose/{name}?files=1（先 down 再删除项目目录）。 */
async function removeProject(p: ComposeProject): Promise<void> {
  if (!p.managed || actionBusy[p.name]) return
  if (
    !(await askConfirm(`确认删除项目「${p.name}」？将执行 down 并删除项目配置文件。`, {
      title: '删除 Compose 项目',
      confirmText: '删除',
      danger: true,
    }))
  ) {
    return
  }
  actionBusy[p.name] = 'delete'
  error.value = ''
  notice.value = ''
  result.value = null
  try {
    const data = await api<ComposeResult>(
      `compose/${encodeURIComponent(p.name)}?files=1`,
      { method: 'DELETE' },
    )
    result.value = { project: p.name, action: 'delete', data }
    notice.value = `项目 ${p.name} 已删除`
    if (logProject.value === p.name) {
      closeLogsPanel()
    }
    await load()
  } catch (err) {
    result.value = { project: p.name, action: 'delete', error: errorMessage(err) }
  } finally {
    delete actionBusy[p.name]
  }
}

// ---------------------------------------------------------------------------
// 项目日志：WS /api/compose/{name}/logs?follow=1&tail=500（所有帧 stream=stdout）
// ---------------------------------------------------------------------------

/** 当前正在查看日志的项目名；null 表示日志面板未打开。 */
const logProject = ref<string | null>(null)
const logLines = ref<string[]>([])
const logStatus = ref('未连接')
const logError = ref('')
/** 日志面板最多保留的行数。 */
const MAX_LOG_LINES = 2000
let logWs: WebSocket | null = null

/** 关闭日志 WebSocket 并解绑事件处理器。 */
function closeLogSocket(sendClose = true): void {
  const ws = logWs
  logWs = null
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

/** 打开指定项目的日志流面板。 */
function openLogs(p: ComposeProject): void {
  if (!p.managed) return
  closeLogSocket(true)
  logProject.value = p.name
  logLines.value = []
  logError.value = ''
  logStatus.value = '连接中…'
  const ws = new WebSocket(
    wsURL(`compose/${encodeURIComponent(p.name)}/logs?follow=1&tail=500`),
  )
  logWs = ws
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
      logError.value = '日志连接失败（Compose 不可用或项目不可管理）'
      logStatus.value = '连接错误'
    }
  }
  ws.onclose = () => {
    if (logWs !== ws) return
    logWs = null
    if (logStatus.value === '连接中…' || logStatus.value === '日志流已连接') {
      logStatus.value = '连接已关闭'
    }
  }
}

/** 关闭日志面板并清空状态。 */
function closeLogsPanel(): void {
  closeLogSocket(true)
  logProject.value = null
  logLines.value = []
  logError.value = ''
  logStatus.value = '未连接'
}

onMounted(() => {
  void load()
})

onBeforeUnmount(() => {
  // 离开页面时终止日志流连接。
  closeLogSocket(true)
})
</script>

<template>
  <section class="page">
    <header class="page-header">
      <div>
        <h1 class="page-title">Compose</h1>
        <p class="page-subtitle">管理 Compose 项目配置与生命周期</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-secondary" type="button" :disabled="loading" @click="load">刷新</button>
        <button class="btn btn-primary" type="button" @click="openCreate">新建项目</button>
      </div>
    </header>

    <div v-if="error" class="alert alert-error">{{ error }}</div>
    <div v-if="notice" class="alert alert-success">{{ notice }}</div>

    <form v-if="showForm" class="card form-card" @submit.prevent="saveProject">
      <h2 class="card-title">{{ editMode ? '编辑 / 覆盖保存项目' : '新建项目' }}</h2>
      <div v-if="formError" class="alert alert-error">{{ formError }}</div>
      <p v-if="editMode" class="muted small">
        保存会覆盖项目目录下的 docker-compose.yml。后端未提供读取现有文件的接口；若下方面板为空，请粘贴完整 YAML 配置。
      </p>
      <div class="form-grid">
        <label class="field">
          <span class="field-label">项目名 *（小写字母/数字开头，允许 _ 与 -）</span>
          <input
            v-model="formName"
            class="input"
            type="text"
            placeholder="my-project"
            :readonly="editMode"
            required
          />
        </label>
        <label class="field field-wide">
          <span class="field-label">docker-compose.yml *</span>
          <textarea
            v-model="formYaml"
            class="input mono"
            rows="14"
            placeholder="services:&#10;  web:&#10;    image: nginx:latest&#10;    ports:&#10;      - &quot;8080:80&quot;"
          ></textarea>
        </label>
      </div>
      <div class="form-actions">
        <button class="btn btn-primary" type="submit" :disabled="saving">
          {{ saving ? '保存中…' : '保存' }}
        </button>
        <button class="btn btn-secondary" type="button" @click="closeForm">取消</button>
      </div>
    </form>

    <!-- 最近一次动作/删除的结果输出 -->
    <div v-if="result" class="card">
      <div class="card-head">
        <h2 class="card-title">执行结果：{{ result.project }} / {{ result.action }}</h2>
        <button class="btn btn-small btn-secondary" type="button" @click="result = null">
          关闭
        </button>
      </div>
      <div v-if="result.error" class="alert alert-error">{{ result.error }}</div>
      <template v-else-if="result.data">
        <div class="row-actions">
          <span :class="result.data.exitCode === 0 ? 'badge badge-running' : 'badge badge-exited'">
            exitCode = {{ result.data.exitCode }}
          </span>
        </div>
        <div class="result-block">
          <div class="field-label">stdout</div>
          <pre class="code-block">{{ result.data.stdout || '（无输出）' }}</pre>
        </div>
        <div class="result-block">
          <div class="field-label">stderr</div>
          <pre class="code-block">{{ result.data.stderr || '（无输出）' }}</pre>
        </div>
      </template>
    </div>

    <div v-if="loading && projects.length === 0" class="card empty">加载中…</div>
    <div v-else-if="projects.length === 0" class="card empty">暂无 Compose 项目</div>
    <div v-else class="project-list">
      <article v-for="p in projects" :key="p.name" class="card project-card">
        <div class="card-head">
          <div>
            <h2 class="card-title">
              {{ p.name }}
              <span :class="p.managed ? 'badge badge-running' : 'badge badge-muted'">
                {{ p.managed ? 'managed' : '非 managed' }}
              </span>
            </h2>
            <div class="muted small">
              容器：{{ p.containers.length }}，运行中：{{ p.runningCount }}
              <span v-if="p.managed && p.composeFile"> · 配置文件：{{ p.composeFile }}</span>
            </div>
          </div>
          <div class="row-actions">
            <template v-if="p.managed">
              <button
                v-for="item in composeActions"
                :key="item.action"
                class="btn btn-small btn-secondary"
                type="button"
                :title="item.hint"
                :disabled="!!actionBusy[p.name]"
                @click="runAction(p, item.action)"
              >
                {{ item.action }}
              </button>
              <button
                class="btn btn-small btn-secondary"
                type="button"
                :disabled="!!actionBusy[p.name]"
                @click="logProject === p.name ? closeLogsPanel() : openLogs(p)"
              >
                {{ logProject === p.name ? '关闭日志' : '日志' }}
              </button>
              <button
                class="btn btn-small btn-secondary"
                type="button"
                :disabled="!!actionBusy[p.name]"
                @click="openEdit(p)"
              >
                编辑配置
              </button>
              <button
                class="btn btn-small btn-danger"
                type="button"
                :disabled="!!actionBusy[p.name]"
                @click="removeProject(p)"
              >
                删除
              </button>
            </template>
            <template v-else>
              <button
                class="btn btn-small btn-secondary"
                type="button"
                :disabled="!!actionBusy[p.name]"
                @click="openEdit(p)"
              >
                保存配置（转为 managed）
              </button>
            </template>
          </div>
        </div>

        <div v-if="!p.managed" class="alert alert-warning">
          该项目仅由容器标签发现，没有受管理的 compose 文件；动作、日志与删除已禁用。可通过「保存配置」创建同名管理文件。
        </div>
        <div v-if="actionBusy[p.name]" class="muted small">正在执行：{{ actionBusy[p.name] }}…</div>

        <div v-if="p.containers.length === 0" class="empty">暂无容器</div>
        <div v-else class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th>服务</th>
                <th>容器名</th>
                <th>状态</th>
                <th>容器 ID</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="c in p.containers" :key="c.id">
                <td>{{ c.service || '-' }}</td>
                <td>
                  <RouterLink class="link" :to="`/containers/${encodeURIComponent(c.id)}`">
                    {{ c.name || c.id.slice(0, 12) }}
                  </RouterLink>
                </td>
                <td>
                  <span :class="c.state === 'running' ? 'badge badge-running' : 'badge badge-exited'">
                    {{ c.state }}
                  </span>
                  <div class="muted small">{{ c.status }}</div>
                </td>
                <td class="mono small">{{ c.id.slice(0, 12) }}</td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- 项目日志面板（仅当前展开的项目显示） -->
        <div v-if="logProject === p.name" class="log-panel">
          <div class="card-head">
            <div class="field-label">
              项目日志：{{ p.name }}
              <span class="muted small">（{{ logStatus }}）</span>
            </div>
            <button class="btn btn-small btn-secondary" type="button" @click="closeLogsPanel">
              关闭
            </button>
          </div>
          <div v-if="logError" class="alert alert-error">{{ logError }}</div>
          <pre class="log-output">{{ logLines.join('') || '暂无日志' }}</pre>
        </div>
      </article>
    </div>
  </section>
</template>
