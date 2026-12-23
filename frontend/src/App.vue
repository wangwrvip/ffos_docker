<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted } from 'vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'
import ConfirmDialog from './components/ConfirmDialog.vue'

/** 本应用在 ffos 中的唯一标识，用于 Host Bridge 消息。 */
const APP_ID = 'com.ffos.docker'
/** 窗口标题；挂载后通过 ffos:window.setTitle 告知宿主。 */
const APP_TITLE = 'Docker 管理'

const route = useRoute()
// 容器详情仍属于「容器」导航项，手动判断前缀以保持侧边栏高亮。
const containersActive = computed(
  () => route.path === '/containers' || route.path.startsWith('/containers/'),
)

// 宿主通过 ffos:context 下发的主题（dark/light）；null 表示未收到宿主主题。
let hostTheme: 'dark' | 'light' | null = null
// 系统偏好主题媒体查询，作为无宿主上下文时的响应式回退。
const media = window.matchMedia('(prefers-color-scheme: dark)')

/** 应用当前主题：宿主显式指定时优先，否则跟随 prefers-color-scheme。 */
function applyTheme(): void {
  const isDark = hostTheme !== null ? hostTheme === 'dark' : media.matches
  document.documentElement.classList.toggle('dark', isDark)
}

/** 系统主题变化回调：仅在宿主未指定主题时重新应用。 */
function handleMediaChange(): void {
  if (hostTheme === null) {
    applyTheme()
  }
}

/** 监听宿主 postMessage：仅处理 v===1 的 ffos:context 主题字段。 */
function handleMessage(event: MessageEvent): void {
  const data = event.data as { v?: unknown; type?: unknown; theme?: unknown } | null
  if (!data || typeof data !== 'object' || data.v !== 1 || data.type !== 'ffos:context') {
    return
  }
  if (data.theme === 'dark' || data.theme === 'light') {
    hostTheme = data.theme
    applyTheme()
  }
}

/** 向宿主窗口发送 Host Bridge 消息；不在 iframe 中时静默跳过。 */
function postToParent(payload: Record<string, unknown>): void {
  if (window.parent && window.parent !== window) {
    window.parent.postMessage(payload, '*')
  }
}

onMounted(() => {
  applyTheme()
  media.addEventListener('change', handleMediaChange)
  window.addEventListener('message', handleMessage)
  // 设置窗口标题并主动请求一次宿主上下文（主题/语言等）。
  postToParent({ type: 'ffos:window.setTitle', v: 1, appId: APP_ID, title: APP_TITLE })
  postToParent({ type: 'ffos:context', v: 1, appId: APP_ID })
})

onBeforeUnmount(() => {
  media.removeEventListener('change', handleMediaChange)
  window.removeEventListener('message', handleMessage)
})
</script>

<template>
  <div class="app-shell">
    <aside class="sidebar">
      <div class="brand">
        <span class="brand-mark" aria-hidden="true">D</span>
        <div>
          <div class="brand-title">Docker 管理</div>
          <div class="brand-sub">com.ffos.docker</div>
        </div>
      </div>
      <nav class="nav" aria-label="主导航">
        <RouterLink class="nav-link" :class="{ active: containersActive }" to="/containers">
          容器
        </RouterLink>
        <RouterLink class="nav-link" active-class="active" to="/images">镜像</RouterLink>
        <RouterLink class="nav-link" active-class="active" to="/registry">镜像仓库</RouterLink>
        <RouterLink class="nav-link" active-class="active" to="/compose">Compose</RouterLink>
        <RouterLink class="nav-link" active-class="active" to="/networks">网络</RouterLink>
        <RouterLink class="nav-link" active-class="active" to="/settings">设置</RouterLink>
      </nav>
    </aside>
    <main class="main">
      <!-- 以完整路径为 key，保证从容器 A 详情切到 B 详情时重新挂载并清理资源。 -->
      <RouterView :key="route.fullPath" />
    </main>
    <!-- 全局应用内确认弹窗：替代受 iframe sandbox 限制的原生 confirm 对话框。 -->
    <ConfirmDialog />
  </div>
</template>
