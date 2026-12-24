<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { api, errorMessage } from '../api'
import { askConfirm } from '../confirm'
import {
  buildAccessURL,
  listQuickAccessPorts,
  openInHostOrTab,
  type QuickAccessPort,
} from '../containerActions'
import type {
  ContainerPort,
  ContainerPortMapping,
  ContainerSummary,
  ContainerVolumeMapping,
  CreateContainerRequest,
} from '../types'

/** 容器列表数据与加载状态。 */
/** 路由实例：用于携带 panel query 跳转容器详情。 */
const router = useRouter()
/** 容器列表数据与加载状态。 */
const containers = ref<ContainerSummary[]>([])
const loading = ref(false)
/** 页面级提示（成功/失败），操作后覆盖更新。 */
const error = ref('')
const notice = ref('')
/** 每行正在执行的操作（容器 id → 动作名），用于禁用按钮避免重复提交。 */
const busy = reactive<Record<string, string>>({})

/** 「新建容器」表单展开状态与表单错误。 */
const showCreate = ref(false)
const formError = ref('')

/** 新建容器表单字段类型：number 输入在 Vue 3 中可能被 v-model 自动转为 number，故资源字段接受两种类型。 */
interface CreateFormState {
  image: string
  name: string
  restartPolicy: string
  network: string
  memoryMiB: string | number
  nanoCpus: string | number
  ports: string
  volumes: string
  env: string
}

/** 新建容器表单输入（提交时统一校验并转换为请求结构）。 */
const form = reactive<CreateFormState>({
  image: '',
  name: '',
  restartPolicy: 'no',
  network: '',
  memoryMiB: '',
  nanoCpus: '',
  ports: '',
  volumes: '',
  env: '',
})

/** 重启策略可选项，与后端 buildCreateContainerRequest 的白名单一致。 */
const restartPolicies = ['no', 'always', 'on-failure', 'unless-stopped']

/** 动作对应的中文提示文本。 */
const actionLabels: Record<string, string> = {
  start: '启动',
  stop: '停止',
  restart: '重启',
  remove: '删除',
}

/** 加载全部容器（all=1 包含已停止容器）。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    containers.value = await api<ContainerSummary[]>('containers?all=1')
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    loading.value = false
  }
}

/** 清空表单为初始值。 */
function resetForm(): void {
  form.image = ''
  form.name = ''
  form.restartPolicy = 'no'
  form.network = ''
  form.memoryMiB = ''
  form.nanoCpus = ''
  form.ports = ''
  form.volumes = ''
  form.env = ''
  formError.value = ''
}

/** 打开/关闭新建表单；打开时清空旧输入与错误。 */
function toggleCreate(): void {
  showCreate.value = !showCreate.value
  if (showCreate.value) {
    resetForm()
  }
}

/**
 * 把端口文本解析为创建请求的端口映射列表：
 * 每行一个 `host:container[/proto]`，也兼容 `hostIp:host:container[/proto]`；
 * 行内空白忽略，非法行抛错由调用方展示。
 */
function parsePorts(text: string): ContainerPortMapping[] {
  const result: ContainerPortMapping[] = []
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim()
    if (line === '') continue
    let body = line
    let protocol: string | undefined
    const slash = body.lastIndexOf('/')
    if (slash !== -1) {
      protocol = body.slice(slash + 1).trim().toLowerCase()
      body = body.slice(0, slash)
    }
    const parts = body.split(':').map((part) => part.trim())
    if (parts.length !== 2 && parts.length !== 3) {
      throw new Error(`端口格式错误：${line}（应为 host:container[/proto]）`)
    }
    const hostPortStr = parts.length === 2 ? parts[0] : parts[1]
    const containerPortStr = parts.length === 2 ? parts[1] : parts[2]
    const hostPort = Number(hostPortStr)
    const containerPort = Number(containerPortStr)
    if (
      !Number.isInteger(hostPort) ||
      hostPort < 1 ||
      hostPort > 65535 ||
      !Number.isInteger(containerPort) ||
      containerPort < 1 ||
      containerPort > 65535
    ) {
      throw new Error(`端口格式错误：${line}（端口需为 1-65535 的整数）`)
    }
    if (protocol !== undefined && protocol !== '' && !['tcp', 'udp', 'sctp'].includes(protocol)) {
      throw new Error(`端口协议错误：${line}（仅支持 tcp/udp/sctp）`)
    }
    const item: ContainerPortMapping = { hostPort, containerPort }
    if (parts.length === 3 && parts[0] !== '') {
      item.hostIp = parts[0]
    }
    if (protocol) {
      item.protocol = protocol
    }
    result.push(item)
  }
  return result
}

/**
 * 把挂载文本解析为绑定挂载列表：
 * 每行一个 `host:container[:ro]`；宿主机与容器内路径都必须是绝对路径。
 */
function parseVolumes(text: string): ContainerVolumeMapping[] {
  const result: ContainerVolumeMapping[] = []
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim()
    if (line === '') continue
    const parts = line.split(':').map((part) => part.trim())
    if (parts.length !== 2 && parts.length !== 3) {
      throw new Error(`挂载格式错误：${line}（应为 host:container[:ro]）`)
    }
    const [hostPath, containerPath, option] = parts
    if (!hostPath.startsWith('/') || !containerPath.startsWith('/')) {
      throw new Error(`挂载路径必须为绝对路径：${line}`)
    }
    let readOnly = false
    if (parts.length === 3) {
      const mode = option.toLowerCase()
      if (mode === 'ro') {
        readOnly = true
      } else if (mode !== 'rw') {
        throw new Error(`挂载选项错误：${line}（仅支持 ro/rw）`)
      }
    }
    const item: ContainerVolumeMapping = { hostPath, containerPath }
    if (readOnly) {
      item.readOnly = true
    }
    result.push(item)
  }
  return result
}

/** 把多行环境变量文本解析为 KEY=VALUE 数组；空行忽略，缺少 "=" 的行报错。 */
function parseEnv(text: string): string[] {
  const result: string[] = []
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim()
    if (line === '') continue
    const idx = line.indexOf('=')
    if (idx <= 0) {
      throw new Error(`环境变量格式错误：${line}（应为 KEY=VALUE）`)
    }
    result.push(line)
  }
  return result
}

/**
 * 提交新建容器表单：
 * 校验并解析端口/挂载/环境变量/资源限制，组装与后端 CreateContainerRequest 一致的 JSON，
 * 成功后刷新列表并收起表单。
 */
async function createContainer(): Promise<void> {
  formError.value = ''
  error.value = ''
  notice.value = ''
  const image = form.image.trim()
  const name = form.name.trim()
  if (image === '') {
    formError.value = '请输入镜像引用'
    return
  }
  if (name === '') {
    formError.value = '请输入容器名'
    return
  }

  let ports: ContainerPortMapping[]
  let volumes: ContainerVolumeMapping[]
  let env: string[]
  try {
    ports = parsePorts(form.ports)
    volumes = parseVolumes(form.volumes)
    env = parseEnv(form.env)
  } catch (err) {
    formError.value = err instanceof Error ? err.message : String(err)
    return
  }

  // number 输入经 v-model 可能为 number，先统一转字符串再 trim，避免对数字调用 trim 抛 TypeError。
  const memoryText = String(form.memoryMiB ?? '').trim()
  const nanoCpusText = String(form.nanoCpus ?? '').trim()
  let memory = 0
  if (memoryText !== '') {
    const mib = Number(memoryText)
    if (!Number.isFinite(mib) || mib < 0) {
      formError.value = '内存限制必须为非负数（MiB）'
      return
    }
    memory = Math.round(mib * 1024 * 1024)
    if (!Number.isSafeInteger(memory) || memory < 0) {
      formError.value = '内存限制数值过大'
      return
    }
  }
  let nanoCpus = 0
  if (nanoCpusText !== '') {
    nanoCpus = Number(nanoCpusText)
    if (!Number.isInteger(nanoCpus) || nanoCpus < 0) {
      formError.value = 'nanoCpus 必须为非负整数（1 核 = 1000000000）'
      return
    }
  }

  const req: CreateContainerRequest = {
    name,
    image,
    restartPolicy: form.restartPolicy,
  }
  if (ports.length > 0) req.ports = ports
  if (volumes.length > 0) req.volumes = volumes
  if (env.length > 0) req.env = env
  if (form.network.trim() !== '') req.network = form.network.trim()
  if (memory > 0) req.memory = memory
  if (nanoCpus > 0) req.nanoCpus = nanoCpus

  try {
    const res = await api<{ id: string }>('containers', { method: 'POST', body: req })
    notice.value = `容器 ${name} 创建成功（${res.id.slice(0, 12)}）`
    showCreate.value = false
    resetForm()
    await load()
  } catch (err) {
    formError.value = errorMessage(err)
  }
}

/** 计算容器可用于快捷访问的 TCP 公开端口（仅运行中容器）。 */
function quickPorts(c: ContainerSummary): QuickAccessPort[] {
  return listQuickAccessPorts(c)
}

/** 打开指定公开端口：用当前页面协议/hostname 构造 URL，并走 Host Bridge 或独立页新标签。 */
function openQuickAccess(port: QuickAccessPort): void {
  error.value = ''
  try {
    const url = buildAccessURL(window.location.protocol, window.location.hostname, port.publicPort)
    openInHostOrTab(url)
  } catch (err) {
    error.value = errorMessage(err)
  }
}

/** 多端口下拉选择后打开对应链接，并把选择框复位到提示项。 */
function onQuickPortSelect(c: ContainerSummary, event: Event): void {
  const select = event.target as HTMLSelectElement
  if (select.value === '') return
  const index = Number(select.value)
  select.value = ''
  const port = quickPorts(c)[index]
  if (port) {
    openQuickAccess(port)
  }
}

/** 跳转到容器详情并携带 panel query，由详情页自动打开终端或日志。 */
function goPanel(c: ContainerSummary, panel: 'terminal' | 'logs'): void {
  error.value = ''
  void router.push({
    path: `/containers/${encodeURIComponent(c.id)}`,
    query: { panel },
  })
}

/** 对单个容器执行 start/stop/restart 动作，成功后刷新列表。 */
async function runAction(c: ContainerSummary, action: 'start' | 'stop' | 'restart'): Promise<void> {
  if (busy[c.id]) return
  busy[c.id] = action
  error.value = ''
  notice.value = ''
  try {
    await api(`containers/${encodeURIComponent(c.id)}/${action}`, { method: 'POST' })
    notice.value = `容器 ${c.name} ${actionLabels[action]}成功`
    await load()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    delete busy[c.id]
  }
}

/** 删除容器：运行中的容器使用 force=1 强制删除（需用户确认）。 */
async function removeContainer(c: ContainerSummary): Promise<void> {
  if (busy[c.id]) return
  const force = c.state === 'running'
  const tip = force
    ? `确认删除运行中的容器「${c.name}」？将强制停止并删除。`
    : `确认删除容器「${c.name}」？`
  // 使用应用内确认弹窗：iframe sandbox 下原生 confirm 对话框恒返回 false。
  if (!(await askConfirm(tip, { title: '删除容器', confirmText: '删除', danger: true }))) {
    return
  }
  busy[c.id] = 'remove'
  error.value = ''
  notice.value = ''
  try {
    const query = force ? '?force=1' : ''
    await api(`containers/${encodeURIComponent(c.id)}${query}`, { method: 'DELETE' })
    notice.value = `容器 ${c.name} 已删除`
    await load()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    delete busy[c.id]
  }
}

/** 格式化端口映射为可读文本，如 0.0.0.0:8080->80/tcp。 */
function formatPorts(ports: ContainerPort[]): string {
  if (!ports || ports.length === 0) return '-'
  return ports
    .map((p) => {
      const proto = p.type || 'tcp'
      if (p.publicPort && p.publicPort > 0) {
        return `${p.ip ? p.ip + ':' : ''}${p.publicPort}->${p.privatePort}/${proto}`
      }
      return `${p.privatePort}/${proto}`
    })
    .join(', ')
}

/** 根据容器状态返回状态徽标样式类。 */
function stateClass(state: string): string {
  if (state === 'running') return 'badge badge-running'
  if (state === 'exited' || state === 'dead') return 'badge badge-exited'
  if (state === 'created' || state === 'paused') return 'badge badge-created'
  return 'badge badge-muted'
}

onMounted(() => {
  void load()
})
</script>

<template>
  <section class="page">
    <header class="page-header">
      <div>
        <h1 class="page-title">容器</h1>
        <p class="page-subtitle">查看、创建与管理宿主机上的 Docker 容器</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-secondary" type="button" :disabled="loading" @click="load">刷新</button>
        <button class="btn btn-primary" type="button" @click="toggleCreate">
          {{ showCreate ? '收起表单' : '新建容器' }}
        </button>
      </div>
    </header>

    <div v-if="error" class="alert alert-error">{{ error }}</div>
    <div v-if="notice" class="alert alert-success">{{ notice }}</div>

    <form v-if="showCreate" class="card form-card" @submit.prevent="createContainer">
      <h2 class="card-title">新建容器</h2>
      <div v-if="formError" class="alert alert-error">{{ formError }}</div>
      <div class="form-grid">
        <label class="field">
          <span class="field-label">镜像引用 *</span>
          <input v-model="form.image" class="input" type="text" placeholder="nginx:latest" required />
        </label>
        <label class="field">
          <span class="field-label">容器名 *</span>
          <input v-model="form.name" class="input" type="text" placeholder="my-nginx" required />
        </label>
        <label class="field">
          <span class="field-label">重启策略</span>
          <select v-model="form.restartPolicy" class="input">
            <option v-for="policy in restartPolicies" :key="policy" :value="policy">{{ policy }}</option>
          </select>
        </label>
        <label class="field">
          <span class="field-label">网络（可选）</span>
          <input v-model="form.network" class="input" type="text" placeholder="bridge" />
        </label>
        <label class="field">
          <span class="field-label">内存上限（MiB，可选）</span>
          <input v-model="form.memoryMiB" class="input" type="number" min="0" step="1" placeholder="512" />
        </label>
        <label class="field">
          <span class="field-label">CPU 配额 nanoCpus（可选，1 核 = 1000000000）</span>
          <input v-model="form.nanoCpus" class="input" type="number" min="0" step="1" placeholder="500000000" />
        </label>
        <label class="field field-wide">
          <span class="field-label">端口映射（每行一个 host:container[/proto]）</span>
          <textarea v-model="form.ports" class="input" rows="3" placeholder="8080:80&#10;8443:443/tcp"></textarea>
        </label>
        <label class="field field-wide">
          <span class="field-label">挂载卷（每行一个 host:container[:ro]）</span>
          <textarea
            v-model="form.volumes"
            class="input"
            rows="3"
            placeholder="/data/html:/usr/share/nginx/html:ro"
          ></textarea>
        </label>
        <label class="field field-wide">
          <span class="field-label">环境变量（每行一个 KEY=VALUE）</span>
          <textarea v-model="form.env" class="input" rows="3" placeholder="TZ=Asia/Shanghai&#10;NODE_ENV=production"></textarea>
        </label>
      </div>
      <div class="form-actions">
        <button class="btn btn-primary" type="submit">创建</button>
        <button class="btn btn-secondary" type="button" @click="toggleCreate">取消</button>
      </div>
    </form>

    <div class="card table-card">
      <div v-if="loading && containers.length === 0" class="empty">加载中…</div>
      <div v-else-if="containers.length === 0" class="empty">暂无容器</div>
      <div v-else class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>名称</th>
              <th>镜像</th>
              <th>状态</th>
              <th>端口</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="c in containers" :key="c.id">
              <td>
                <RouterLink class="link" :to="`/containers/${encodeURIComponent(c.id)}`">
                  {{ c.name }}
                </RouterLink>
                <div class="mono muted small">{{ c.id.slice(0, 12) }}</div>
                <div v-if="c.composeProject" class="muted small">Compose: {{ c.composeProject }}</div>
              </td>
              <td class="mono small">{{ c.image }}</td>
              <td>
                <span :class="stateClass(c.state)">{{ c.state }}</span>
                <div class="muted small">{{ c.status }}</div>
              </td>
              <td class="mono small">{{ formatPorts(c.ports) }}</td>
              <td>
                <div class="row-actions">
                  <template v-if="quickPorts(c).length === 1">
                    <button
                      class="btn btn-small btn-secondary"
                      type="button"
                      @click="openQuickAccess(quickPorts(c)[0])"
                    >
                      打开链接
                    </button>
                  </template>
                  <select
                    v-else-if="quickPorts(c).length > 1"
                    class="input quick-access-select"
                    aria-label="打开链接"
                    :value="''"
                    @change="onQuickPortSelect(c, $event)"
                  >
                    <option value="" disabled>打开链接（{{ quickPorts(c).length }}）</option>
                    <option
                      v-for="(port, index) in quickPorts(c)"
                      :key="`${port.publicPort}-${port.privatePort}`"
                      :value="index"
                    >
                      {{ port.publicPort }} → {{ port.privatePort }}/tcp
                    </option>
                  </select>
                  <button
                    v-if="c.state === 'running'"
                    class="btn btn-small btn-secondary"
                    type="button"
                    :disabled="!!busy[c.id]"
                    @click="goPanel(c, 'terminal')"
                  >
                    Shell
                  </button>
                  <button
                    class="btn btn-small btn-secondary"
                    type="button"
                    @click="goPanel(c, 'logs')"
                  >
                    日志
                  </button>
                  <button
                    v-if="c.state !== 'running'"
                    class="btn btn-small btn-primary"
                    type="button"
                    :disabled="!!busy[c.id]"
                    @click="runAction(c, 'start')"
                  >
                    启动
                  </button>
                  <button
                    v-if="c.state === 'running'"
                    class="btn btn-small btn-secondary"
                    type="button"
                    :disabled="!!busy[c.id]"
                    @click="runAction(c, 'stop')"
                  >
                    停止
                  </button>
                  <button
                    class="btn btn-small btn-secondary"
                    type="button"
                    :disabled="!!busy[c.id]"
                    @click="runAction(c, 'restart')"
                  >
                    重启
                  </button>
                  <button
                    class="btn btn-small btn-danger"
                    type="button"
                    :disabled="!!busy[c.id]"
                    @click="removeContainer(c)"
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
  </section>
</template>

<style scoped>
/* 多端口快捷访问下拉：覆盖 .input 的 100% 宽度，保持与行内按钮紧凑一致。 */
.quick-access-select {
  width: auto;
  min-width: 126px;
  padding: 4px 8px;
  font-size: 12.5px;
  line-height: 1.35;
}
</style>
