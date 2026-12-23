<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { api, errorMessage } from '../api'
import {
  buildContainerRunRequest,
  defaultPortRows,
  type ContainerEnvRow,
  type ContainerMountRow,
  type ContainerPortRow,
} from '../containerForm'
import type {
  CreateContainerRequest,
  ImageInspect,
  NetworkSummary,
} from '../types'

/** 弹窗属性：预选镜像与可选的同镜像标签列表（多标签时允许切换）。 */
const props = withDefaults(
  defineProps<{
    /** 预选镜像引用。 */
    image: string
    /** 同一镜像的所有可运行引用；为空时仅使用 image。 */
    imageOptions?: string[]
    /** 镜像完整 ID；提供时优先用其查询镜像默认端口（避免多标签切换重复查询）。 */
    imageId?: string
  }>(),
  { imageOptions: () => [], imageId: '' },
)

/** 创建/启动结果事件；startError 非空表示容器已创建但启动失败。 */
const emit = defineEmits<{
  (event: 'close'): void
  (event: 'created', payload: { id: string; name: string; started: boolean; startError?: string }): void
}>()

/** 动态端口行在表单内附带稳定 id，避免删除中间行时 DOM 复用错位。 */
interface PortRowState extends ContainerPortRow {
  id: number
}
/** 动态挂载行。 */
interface MountRowState extends ContainerMountRow {
  id: number
}
/** 动态环境变量行。 */
interface EnvRowState extends ContainerEnvRow {
  id: number
}

/** 基础表单字段状态（动态行单独维护，提交时合并为 ContainerRunFormInput）。 */
interface RunFormState {
  name: string
  image: string
  restartPolicy: string
  network: string
  memoryMiB: string
  cpuCores: string
  privileged: boolean
  capAdd: string
  capDrop: string
  command: string
}

/** 从镜像引用推导默认容器名：取末段去掉标签，替换非法字符并保证至少 2 个字符。 */
function defaultContainerName(image: string): string {
  const withoutDigest = image.split('@')[0] ?? image
  const lastSegment = withoutDigest.split('/').pop() ?? ''
  const colon = lastSegment.lastIndexOf(':')
  let base = colon > 0 ? lastSegment.slice(0, colon) : lastSegment
  base = base.replace(/[^a-zA-Z0-9_.-]/g, '-').replace(/^[^a-zA-Z0-9]+/, '')
  if (base.length < 2) {
    base = `${base || 'container'}-1`
  }
  return base.slice(0, 64)
}

/** 可选镜像引用列表：多标签镜像允许在弹窗内切换运行标签。 */
const imageChoices = computed(() =>
  props.imageOptions.length > 0 ? props.imageOptions : [props.image],
)

/** 表单基础字段状态。 */
const form = reactive<RunFormState>({
  name: defaultContainerName(props.image),
  image: imageChoices.value[0] ?? props.image,
  restartPolicy: 'no',
  network: '',
  memoryMiB: '',
  cpuCores: '',
  privileged: false,
  capAdd: '',
  capDrop: '',
  command: '',
})

/** 动态行列表与稳定 id 计数器。 */
const portRows = reactive<PortRowState[]>([])
const mountRows = reactive<MountRowState[]>([])
const envRows = reactive<EnvRowState[]>([])
let nextRowId = 1

/** 创建后是否立即启动，默认与飞牛一致为开启。 */
const startAfterCreate = ref(true)
/** 提交中状态，防止重复创建。 */
const submitting = ref(false)
/** 表单级错误文本（前端校验或后端返回）。 */
const formError = ref('')
/** 可选网络列表与加载错误。 */
const networks = ref<NetworkSummary[]>([])
const networkError = ref('')
/** 镜像默认暴露端口加载状态、错误与预填提示。 */
const imageDefaultsLoading = ref(false)
const imageDefaultsError = ref('')
const imagePortHint = ref('')
/** 组件是否已卸载：异步请求返回时据此丢弃状态更新。 */
let unmounted = false
/** 容器名输入框引用，弹窗打开时自动聚焦。 */
const nameInput = ref<HTMLInputElement | null>(null)

/** 重启策略选项与后端白名单一致。 */
const restartPolicies = [
  { value: 'no', label: '不自动重启（no）' },
  { value: 'always', label: '总是重启（always）' },
  { value: 'on-failure', label: '失败时重启（on-failure）' },
  { value: 'unless-stopped', label: '除非手动停止（unless-stopped）' },
]

/** 添加一行空白端口映射。 */
function addPortRow(): void {
  portRows.push({ id: nextRowId++, hostPort: '', containerPort: '', protocol: 'tcp' })
}

/**
 * 应用镜像默认暴露端口：把每个默认端口作为“本地端口=容器端口”的待填行追加，
 * 已存在相同容器端口与协议的行不重复添加；用户可继续修改本地端口或删除行。
 */
function applyDefaultPorts(exposed: ImageInspect['exposedPorts']): void {
  const defaults = defaultPortRows(exposed)
  if (defaults.length === 0) {
    imagePortHint.value = '该镜像未声明默认暴露端口，可点击“添加端口”手动填写'
    return
  }
  let added = 0
  for (const row of defaults) {
    const exists = portRows.some(
      (existing) =>
        String(existing.containerPort).trim() === row.containerPort &&
        existing.protocol === row.protocol,
    )
    if (!exists) {
      portRows.push({ id: nextRowId++, ...row })
      added++
    }
  }
  imagePortHint.value =
    added > 0
      ? '已按镜像默认暴露端口预填端口映射（本地端口默认与容器端口相同，可修改或删除）'
      : '已加载镜像默认暴露端口'
}

/**
 * 读取镜像默认暴露端口并预填端口映射：
 * 通过 GET /api/images/inspect?id=<imageId 或镜像引用> 获取；失败仅提示，不阻塞手动填写与提交。
 */
async function loadImageDefaults(): Promise<void> {
  imageDefaultsLoading.value = true
  imageDefaultsError.value = ''
  try {
    const id = props.imageId || form.image
    const info = await api<ImageInspect>(
      'images/inspect?id=' + encodeURIComponent(id),
    )
    if (unmounted) return
    applyDefaultPorts(info.exposedPorts ?? [])
  } catch (err) {
    if (unmounted) return
    imageDefaultsError.value = `镜像默认端口加载失败：${errorMessage(err)}`
  } finally {
    if (!unmounted) {
      imageDefaultsLoading.value = false
    }
  }
}

/** 删除指定端口映射行。 */
function removePortRow(index: number): void {
  portRows.splice(index, 1)
}

/** 添加一行存储挂载。 */
function addMountRow(): void {
  mountRows.push({ id: nextRowId++, hostPath: '', containerPath: '', readOnly: false })
}

/** 删除指定存储挂载行。 */
function removeMountRow(index: number): void {
  mountRows.splice(index, 1)
}

/** 添加一行环境变量。 */
function addEnvRow(): void {
  envRows.push({ id: nextRowId++, key: '', value: '' })
}

/** 删除指定环境变量行。 */
function removeEnvRow(index: number): void {
  envRows.splice(index, 1)
}

/** 关闭弹窗：提交中忽略关闭请求，避免请求结果与卸载竞态。 */
function requestClose(): void {
  if (!submitting.value) {
    emit('close')
  }
}

/**
 * 提交运行表单：
 * 1. 使用 containerForm.ts 校验并组装 POST /api/containers 请求；
 * 2. 勾选“创建后立即启动”时再调用 /api/containers/{id}/start；
 * 3. 启动失败时仍上报已创建的容器 id 与错误，由父页面提示并刷新列表。
 */
async function submit(): Promise<void> {
  if (submitting.value) return
  formError.value = ''
  let req: CreateContainerRequest
  try {
    req = buildContainerRunRequest({
      ...form,
      ports: [...portRows],
      mounts: [...mountRows],
      env: [...envRows],
    })
  } catch (err) {
    formError.value = err instanceof Error ? err.message : String(err)
    return
  }

  submitting.value = true
  try {
    const res = await api<{ id: string }>('containers', { method: 'POST', body: req })
    let started = false
    let startError = ''
    if (startAfterCreate.value) {
      try {
        await api(`containers/${encodeURIComponent(res.id)}/start`, { method: 'POST' })
        started = true
      } catch (err) {
        startError = errorMessage(err)
      }
    }
    emit('created', {
      id: res.id,
      name: req.name,
      started,
      startError: startError || undefined,
    })
  } catch (err) {
    formError.value = errorMessage(err)
  } finally {
    submitting.value = false
  }
}

/** 加载可选网络列表供“网络”下拉选择；失败不阻塞创建，仅提示。
 * 内置 bridge/host/none 不作为自定义网络选项：默认网络已由 empty 值表达，
 * 后端创建接口通过 NetworkingConfig.EndpointsConfig 接入自定义网络。 */
async function loadNetworks(): Promise<void> {
  try {
    const list = await api<NetworkSummary[]>('networks')
    networks.value = list.filter(
      (network) => !['bridge', 'host', 'none'].includes(network.name),
    )
  } catch (err) {
    networkError.value = `网络列表加载失败：${errorMessage(err)}`
  }
}

/** 全局 Escape 监听：弹窗打开时按 Escape 请求关闭。 */
function handleKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    requestClose()
  }
}

onMounted(() => {
  void loadNetworks()
  void loadImageDefaults()
  window.addEventListener('keydown', handleKeydown, true)
  void nextTick(() => {
    nameInput.value?.focus()
    nameInput.value?.select()
  })
})

onBeforeUnmount(() => {
  unmounted = true
  window.removeEventListener('keydown', handleKeydown, true)
})
</script>

<template>
  <div class="run-overlay" @click.self="requestClose">
    <div
      class="run-dialog"
      role="dialog"
      aria-modal="true"
      :aria-label="`运行镜像 ${form.image}`"
    >
      <header class="run-header">
        <div>
          <h2 class="card-title">运行镜像</h2>
          <div class="mono muted small">{{ form.image }}</div>
        </div>
        <button
          class="btn btn-secondary btn-small"
          type="button"
          :disabled="submitting"
          @click="requestClose"
        >
          关闭
        </button>
      </header>

      <div v-if="formError" class="alert alert-error">{{ formError }}</div>

      <form class="run-form" @submit.prevent="submit">
        <fieldset class="run-section" :disabled="submitting">
          <legend>基本设置</legend>
          <div class="form-grid">
            <label v-if="imageChoices.length > 1" class="field field-wide">
              <span class="field-label">镜像标签</span>
              <select v-model="form.image" class="input">
                <option v-for="choice in imageChoices" :key="choice" :value="choice">
                  {{ choice }}
                </option>
              </select>
            </label>
            <label class="field">
              <span class="field-label">容器名 *</span>
              <input
                ref="nameInput"
                v-model="form.name"
                class="input"
                type="text"
                maxlength="64"
                required
                placeholder="my-nginx"
              />
            </label>
            <label class="field">
              <span class="field-label">重启策略</span>
              <select v-model="form.restartPolicy" class="input">
                <option v-for="policy in restartPolicies" :key="policy.value" :value="policy.value">
                  {{ policy.label }}
                </option>
              </select>
            </label>
            <label class="field">
              <span class="field-label">网络</span>
              <select v-model="form.network" class="input">
                <option value="">默认网络（Docker bridge）</option>
                <option v-for="network in networks" :key="network.id" :value="network.name">
                  {{ network.name }}（{{ network.driver }}）
                </option>
              </select>
              <span v-if="networkError" class="muted small">{{ networkError }}</span>
            </label>
            <label class="field">
              <span class="field-label">CPU 限制（核，可选）</span>
              <input
                v-model="form.cpuCores"
                class="input"
                type="number"
                min="0.1"
                step="0.1"
                placeholder="例如 0.5"
              />
            </label>
            <label class="field">
              <span class="field-label">内存限制（MiB，可选）</span>
              <input
                v-model="form.memoryMiB"
                class="input"
                type="number"
                min="1"
                step="1"
                placeholder="例如 512"
              />
            </label>
            <label class="checkbox-row field-wide">
              <input v-model="form.privileged" type="checkbox" />
              <span>高权限运行（--privileged）</span>
            </label>
          </div>
        </fieldset>

        <div class="run-section">
          <div class="section-head">
            <div class="section-title-group">
              <h3 class="section-title">端口映射</h3>
              <span v-if="imageDefaultsLoading" class="muted small">
                正在读取镜像默认端口…
              </span>
            </div>
            <button
              class="btn btn-secondary btn-small"
              type="button"
              :disabled="submitting"
              @click="addPortRow"
            >
              添加端口
            </button>
          </div>
          <div v-if="imageDefaultsError" class="alert alert-error">{{ imageDefaultsError }}</div>
          <div v-else-if="imagePortHint" class="muted small">{{ imagePortHint }}</div>
          <div v-if="portRows.length === 0 && !imageDefaultsLoading" class="muted small">
            未配置端口映射（可点击“添加端口”手动填写）
          </div>
          <div v-for="(row, index) in portRows" :key="row.id" class="dynamic-row port-row">
            <input
              v-model="row.hostPort"
              class="input"
              type="number"
              min="1"
              max="65535"
              placeholder="本地端口"
              aria-label="本地端口"
              :disabled="submitting"
            />
            <span class="arrow muted" aria-hidden="true">→</span>
            <input
              v-model="row.containerPort"
              class="input"
              type="number"
              min="1"
              max="65535"
              placeholder="容器端口"
              aria-label="容器端口"
              :disabled="submitting"
            />
            <select
              v-model="row.protocol"
              class="input"
              aria-label="协议"
              :disabled="submitting"
            >
              <option value="tcp">TCP</option>
              <option value="udp">UDP</option>
              <option value="sctp">SCTP</option>
            </select>
            <button
              class="btn btn-secondary btn-small"
              type="button"
              :disabled="submitting"
              @click="removePortRow(index)"
            >
              删除
            </button>
          </div>
        </div>

        <div class="run-section">
          <div class="section-head">
            <h3 class="section-title">存储映射</h3>
            <button
              class="btn btn-secondary btn-small"
              type="button"
              :disabled="submitting"
              @click="addMountRow"
            >
              添加挂载
            </button>
          </div>
          <div v-if="mountRows.length === 0" class="muted small">未配置存储映射</div>
          <div v-for="(row, index) in mountRows" :key="row.id" class="dynamic-row mount-row">
            <input
              v-model="row.hostPath"
              class="input"
              type="text"
              placeholder="本地路径，如 /data/app"
              aria-label="本地路径"
              :disabled="submitting"
            />
            <input
              v-model="row.containerPath"
              class="input"
              type="text"
              placeholder="装载路径，如 /app/data"
              aria-label="装载路径"
              :disabled="submitting"
            />
            <select
              v-model="row.readOnly"
              class="input"
              aria-label="挂载权限"
              :disabled="submitting"
            >
              <option :value="false">读写</option>
              <option :value="true">只读</option>
            </select>
            <button
              class="btn btn-secondary btn-small"
              type="button"
              :disabled="submitting"
              @click="removeMountRow(index)"
            >
              删除
            </button>
          </div>
        </div>

        <div class="run-section">
          <div class="section-head">
            <h3 class="section-title">环境变量</h3>
            <button
              class="btn btn-secondary btn-small"
              type="button"
              :disabled="submitting"
              @click="addEnvRow"
            >
              添加变量
            </button>
          </div>
          <div v-if="envRows.length === 0" class="muted small">未配置环境变量</div>
          <div v-for="(row, index) in envRows" :key="row.id" class="dynamic-row env-row">
            <input
              v-model="row.key"
              class="input"
              type="text"
              placeholder="变量名，如 TZ"
              aria-label="变量名"
              :disabled="submitting"
            />
            <input
              v-model="row.value"
              class="input"
              type="text"
              placeholder="变量值，如 Asia/Shanghai"
              aria-label="变量值"
              :disabled="submitting"
            />
            <button
              class="btn btn-secondary btn-small"
              type="button"
              :disabled="submitting"
              @click="removeEnvRow(index)"
            >
              删除
            </button>
          </div>
        </div>

        <fieldset class="run-section" :disabled="submitting">
          <legend>功能与命令</legend>
          <div class="form-grid">
            <label class="field">
              <span class="field-label">添加能力（逗号/空格分隔）</span>
              <input
                v-model="form.capAdd"
                class="input"
                type="text"
                placeholder="NET_ADMIN, SYS_TIME"
              />
            </label>
            <label class="field">
              <span class="field-label">移除能力（逗号/空格分隔）</span>
              <input v-model="form.capDrop" class="input" type="text" placeholder="MKNOD" />
            </label>
            <label class="field field-wide">
              <span class="field-label">启动命令（可选）</span>
              <input
                v-model="form.command"
                class="input"
                type="text"
                placeholder="nginx -g 'daemon off;'"
              />
            </label>
            <label class="checkbox-row field-wide">
              <input v-model="startAfterCreate" type="checkbox" />
              <span>创建后立即启动</span>
            </label>
          </div>
        </fieldset>

        <footer class="run-actions">
          <button
            class="btn btn-secondary"
            type="button"
            :disabled="submitting"
            @click="requestClose"
          >
            取消
          </button>
          <button class="btn btn-primary" type="submit" :disabled="submitting">
            {{ submitting ? (startAfterCreate ? '创建并启动中…' : '创建中…') : '运行' }}
          </button>
        </footer>
      </form>
    </div>
  </div>
</template>

<style scoped>
/* 运行弹窗遮罩：层级低于全局确认弹窗，避免与删除确认冲突。 */
.run-overlay {
  position: fixed;
  inset: 0;
  z-index: 900;
  background: rgba(15, 23, 42, 0.55);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
}

/* 弹窗主体：限制高度并内部滚动，窄屏自适应宽度。 */
.run-dialog {
  width: min(760px, 100%);
  max-height: min(88vh, 860px);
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

/* 标题栏：左侧标题与镜像引用，右侧关闭按钮。 */
.run-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

.run-form {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

/* 分组框：沿用主题边框，重置 fieldset 默认间距。 */
.run-section {
  margin: 0;
  padding: 12px;
  border: 1px solid var(--border);
  border-radius: 8px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.run-section legend {
  padding: 0 6px;
  font-size: 13px;
  font-weight: 650;
}

.section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.section-title-group {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.section-title {
  margin: 0;
  font-size: 13px;
  font-weight: 650;
}

/* 动态行：各列表使用独立列宽，输入过多时在窄屏折叠为单列。 */
.dynamic-row {
  display: grid;
  gap: 6px;
  align-items: center;
}

.port-row {
  grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr) 92px auto;
}

.mount-row {
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) 92px auto;
}

.env-row {
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr) auto;
}

.arrow {
  font-size: 12px;
}

.run-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  flex-wrap: wrap;
}

@media (max-width: 760px) {
  .port-row,
  .mount-row,
  .env-row {
    grid-template-columns: minmax(0, 1fr);
  }

  .port-row .arrow {
    display: none;
  }
}
</style>
