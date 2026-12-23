<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import {
  ApiError,
  api,
  errorMessage,
  getPlatformSettings,
  patchPlatformSettings,
} from '../api'
import { askConfirm } from '../confirm'
import type { DockerSettings, PlatformSettingsResponse, SystemInfo } from '../types'

// ---------------------------------------------------------------------------
// Docker 系统信息（GET /api/system/info）
// ---------------------------------------------------------------------------

const info = ref<SystemInfo | null>(null)
const infoLoading = ref(false)
const infoError = ref('')

/** 加载本应用后端的 Docker 系统信息。 */
async function loadInfo(): Promise<void> {
  infoLoading.value = true
  infoError.value = ''
  try {
    info.value = await api<SystemInfo>('system/info')
  } catch (err) {
    infoError.value = errorMessage(err)
  } finally {
    infoLoading.value = false
  }
}

// ---------------------------------------------------------------------------
// ffos 平台 Docker daemon 设置（同源 /api/v1/docker/settings）
// ---------------------------------------------------------------------------

/** 平台设置是否可用；false 时表单降级为只读禁用态。 */
const platformAvailable = ref(false)
const platformLoading = ref(false)
/** 是否已经完成过一次平台设置探测（用于区分「加载中」与「不可用」）。 */
const platformChecked = ref(false)
/** 降级提示或平台接口不可用说明。 */
const platformNotice = ref('')
/** 最近一次保存/加载的具体错误。 */
const platformError = ref('')
const saveNotice = ref('')
const saving = ref(false)
/** Docker 服务当前是否 active（来自平台响应 status.active）。 */
const daemonActive = ref<boolean | null>(null)

/** 设置表单的本地输入模型（镜像源用多行文本编辑）。 */
const form = reactive({
  registryMirrorsText: '',
  httpProxy: '',
  httpsProxy: '',
  noProxy: '',
  dataRoot: '',
  liveRestore: false,
})

/** 表单快照类型，用于判断哪些顶层设置键发生了变化。 */
interface FormSnapshot {
  registryMirrorsText: string
  httpProxy: string
  httpsProxy: string
  noProxy: string
  dataRoot: string
  liveRestore: boolean
}

/** 取得当前表单值快照。 */
function snapshot(): FormSnapshot {
  return {
    registryMirrorsText: form.registryMirrorsText,
    httpProxy: form.httpProxy,
    httpsProxy: form.httpsProxy,
    noProxy: form.noProxy,
    dataRoot: form.dataRoot,
    liveRestore: form.liveRestore,
  }
}

/** 最近一次从平台加载（或保存成功）后的基线，用于生成最小 PATCH 子集。 */
let baseline: FormSnapshot = snapshot()

/** 把平台响应的 settings/status 回填到表单与基线。 */
function applySettings(res: PlatformSettingsResponse): void {
  const s = res.settings
  form.registryMirrorsText = (s.registryMirrors ?? []).join('\n')
  form.httpProxy = s.proxies?.['http-proxy'] ?? ''
  form.httpsProxy = s.proxies?.['https-proxy'] ?? ''
  form.noProxy = s.proxies?.['no-proxy'] ?? ''
  form.dataRoot = s.dataRoot ?? ''
  form.liveRestore = Boolean(s.liveRestore)
  daemonActive.value = typeof res.status?.active === 'boolean' ? res.status.active : null
  baseline = snapshot()
}

/** 把镜像源多行文本解析为 URL 数组（去空行与首尾空白）。 */
function parseMirrors(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0)
}

/** 判断两个字符串数组是否逐项相等（顺序敏感）。 */
function sameStringArray(a: string[], b: string[]): boolean {
  if (a.length !== b.length) return false
  return a.every((item, idx) => item === b[idx])
}

/** 根据失败原因生成降级提示：区分 API 不存在/网络不可达、权限不足与读取失败。 */
function platformUnavailableMessage(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 404) {
      // 平台未提供该接口（如旧版 ffos）：使用与需求文档一致的降级原文。
      return '当前平台未提供 Docker 设置 API，仅显示只读信息'
    }
    if (err.status === 401 || err.status === 403) {
      return '当前会话无权访问平台 Docker 设置 API，仅显示只读信息。'
    }
    // 5xx 等读取失败保留后端具体错误信息，避免误报为「API 不存在」。
    const detail = err.code ? `${err.message}（${err.code}）` : err.message
    return `读取 Docker 设置失败：${detail}，仅显示只读信息。`
  }
  // fetch 网络错误/宿主不可达（如 ffos-app dev 下无平台接口）按 API 不可用降级。
  return '当前平台未提供 Docker 设置 API，仅显示只读信息'
}

/** 加载平台 Docker 设置；任何失败都降级为只读，不阻塞其他页面。 */
async function loadPlatform(): Promise<void> {
  platformLoading.value = true
  platformError.value = ''
  saveNotice.value = ''
  try {
    const res = await getPlatformSettings()
    applySettings(res)
    platformAvailable.value = true
    platformNotice.value = ''
  } catch (err) {
    platformAvailable.value = false
    daemonActive.value = null
    platformNotice.value = platformUnavailableMessage(err)
  } finally {
    platformLoading.value = false
    platformChecked.value = true
  }
}

/**
 * 保存 daemon 设置：
 * 只把相较基线发生变化的顶层键组成 PATCH 子集（registryMirrors/proxies/dataRoot/liveRestore），
 * 保存前弹出确认框提示会重启 Docker；成功后用响应刷新表单与基线，失败展示错误。
 */
async function saveSettings(): Promise<void> {
  if (!platformAvailable.value || saving.value) return
  platformError.value = ''
  saveNotice.value = ''

  const mirrors = parseMirrors(form.registryMirrorsText)
  const proxies: DockerSettings['proxies'] = {
    'http-proxy': form.httpProxy.trim(),
    'https-proxy': form.httpsProxy.trim(),
    'no-proxy': form.noProxy.trim(),
  }
  const dataRoot = form.dataRoot.trim()
  const liveRestore = form.liveRestore

  const patch: Partial<DockerSettings> = {}
  if (!sameStringArray(mirrors, parseMirrors(baseline.registryMirrorsText))) {
    patch.registryMirrors = mirrors
  }
  if (
    proxies['http-proxy'] !== baseline.httpProxy.trim() ||
    proxies['https-proxy'] !== baseline.httpsProxy.trim() ||
    proxies['no-proxy'] !== baseline.noProxy.trim()
  ) {
    patch.proxies = proxies
  }
  if (dataRoot !== baseline.dataRoot.trim()) {
    patch.dataRoot = dataRoot
  }
  if (liveRestore !== baseline.liveRestore) {
    patch.liveRestore = liveRestore
  }

  if (Object.keys(patch).length === 0) {
    saveNotice.value = '没有需要保存的变更。'
    return
  }
  if (
    !(await askConfirm('保存将重启 Docker，运行中的容器会重启。确认继续？', {
      title: '保存并重启 Docker',
      confirmText: '继续',
    }))
  ) {
    return
  }

  saving.value = true
  try {
    const res = await patchPlatformSettings(patch)
    applySettings(res)
    saveNotice.value = 'Docker 设置已保存，Docker 服务已重启。'
  } catch (err) {
    platformError.value = errorMessage(err)
  } finally {
    saving.value = false
  }
}

/** 刷新系统信息与平台设置（各自独立捕获错误，互不阻塞）。 */
async function reloadAll(): Promise<void> {
  await Promise.all([loadInfo(), loadPlatform()])
}

onMounted(() => {
  void reloadAll()
})
</script>

<template>
  <section class="page">
    <header class="page-header">
      <div>
        <h1 class="page-title">设置</h1>
        <p class="page-subtitle">查看 Docker 运行信息与 daemon 配置</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-secondary" type="button" :disabled="infoLoading || platformLoading" @click="reloadAll">
          刷新
        </button>
      </div>
    </header>

    <!-- Docker 系统信息 -->
    <div class="card">
      <div class="card-head">
        <h2 class="card-title">系统信息</h2>
        <span v-if="infoLoading" class="muted small">加载中…</span>
      </div>
      <div v-if="infoError" class="alert alert-error">{{ infoError }}</div>
      <div v-else-if="info" class="info-grid">
        <div class="info-item">
          <dt>Docker 版本</dt>
          <dd>{{ info.dockerVersion || '-' }}</dd>
        </div>
        <div class="info-item">
          <dt>API 版本</dt>
          <dd>{{ info.apiVersion || '-' }}</dd>
        </div>
        <div class="info-item">
          <dt>操作系统 / 架构</dt>
          <dd>{{ info.os || '-' }} / {{ info.arch || '-' }}</dd>
        </div>
        <div class="info-item">
          <dt>存储驱动</dt>
          <dd>{{ info.storageDriver || '-' }}</dd>
        </div>
        <div class="info-item">
          <dt>data-root</dt>
          <dd class="mono">{{ info.rootDir || '-' }}</dd>
        </div>
        <div class="info-item">
          <dt>容器（运行中 / 总数）</dt>
          <dd>{{ info.containersRunning }} / {{ info.containers }}</dd>
        </div>
        <div class="info-item">
          <dt>镜像总数</dt>
          <dd>{{ info.images }}</dd>
        </div>
        <div class="info-item">
          <dt>镜像源</dt>
          <dd>
            <template v-if="info.registryMirrors.length > 0">
              <div v-for="mirror in info.registryMirrors" :key="mirror" class="mono small">
                {{ mirror }}
              </div>
            </template>
            <span v-else class="muted">未配置</span>
          </dd>
        </div>
      </div>
      <div v-else-if="!infoLoading" class="empty">暂无系统信息</div>
    </div>

    <!-- ffos 平台 Docker daemon 设置 -->
    <div class="card">
      <div class="card-head">
        <h2 class="card-title">Docker Daemon 设置</h2>
        <span v-if="daemonActive !== null" :class="daemonActive ? 'badge badge-running' : 'badge badge-exited'">
          Docker 服务：{{ daemonActive ? 'active' : 'inactive' }}
        </span>
      </div>

      <div v-if="platformLoading && !platformChecked" class="empty">正在加载平台设置…</div>
      <div v-if="platformChecked && !platformAvailable" class="alert alert-warning">
        {{ platformNotice }}
      </div>
      <div v-if="platformChecked && platformAvailable && daemonActive === false" class="alert alert-warning">
        Docker 服务当前未处于运行状态（status.active = false），保存可能导致启动失败。
      </div>
      <div v-if="saveNotice" class="alert alert-success">{{ saveNotice }}</div>
      <div v-if="platformError" class="alert alert-error">{{ platformError }}</div>

      <p class="muted small">
        以下配置由 ffos 平台写入 /etc/docker/daemon.json 并重启 Docker 服务。保存将重启 Docker，运行中的容器会重启。
      </p>

      <form class="settings-form" @submit.prevent="saveSettings">
        <fieldset class="settings-fieldset" :disabled="!platformAvailable || saving">
          <label class="field field-wide">
            <span class="field-label">镜像源 registry-mirrors（每行一个 URL）</span>
            <textarea
              v-model="form.registryMirrorsText"
              class="input"
              rows="4"
              placeholder="https://registry-1.docker.io&#10;https://mirror.example.com"
            ></textarea>
          </label>
          <div class="form-grid">
            <label class="field">
              <span class="field-label">http-proxy</span>
              <input
                v-model="form.httpProxy"
                class="input"
                type="text"
                placeholder="http://proxy.example.com:8080"
              />
            </label>
            <label class="field">
              <span class="field-label">https-proxy</span>
              <input
                v-model="form.httpsProxy"
                class="input"
                type="text"
                placeholder="http://proxy.example.com:8080"
              />
            </label>
            <label class="field">
              <span class="field-label">no-proxy</span>
              <input
                v-model="form.noProxy"
                class="input"
                type="text"
                placeholder="localhost,127.0.0.1,.internal"
              />
            </label>
            <label class="field">
              <span class="field-label">data-root</span>
              <input
                v-model="form.dataRoot"
                class="input"
                type="text"
                placeholder="/var/lib/docker"
              />
            </label>
          </div>
          <label class="checkbox-row">
            <input v-model="form.liveRestore" type="checkbox" />
            <span>启用 live-restore（重启 daemon 时保持容器运行）</span>
          </label>
        </fieldset>

        <div class="form-actions">
          <button
            class="btn btn-primary"
            type="submit"
            :disabled="!platformAvailable || saving || platformLoading"
          >
            {{ saving ? '保存并重启中…' : '保存并重启 Docker' }}
          </button>
          <span v-if="!platformAvailable && platformChecked" class="muted small">
            表单已禁用（只读降级）
          </span>
        </div>
      </form>
    </div>
  </section>
</template>
