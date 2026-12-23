<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { confirmState, resolveConfirm } from '../confirm'

/** 确认按钮 DOM 引用：弹窗打开时自动聚焦，支持直接回车确认。 */
const confirmButton = ref<HTMLButtonElement | null>(null)

/**
 * 全局键盘监听：确认框可见时按 Escape 取消。
 * 使用捕获阶段并阻止传播，避免宿主 iframe 同时处理该按键。
 */
function handleKeydown(event: KeyboardEvent): void {
  if (!confirmState.visible) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    resolveConfirm(false)
  }
}

/** 在下次 DOM 更新后聚焦确认按钮。 */
function focusConfirm(): void {
  void nextTick(() => {
    confirmButton.value?.focus()
  })
}

// 每次打开弹窗（visible 由 false → true）都把焦点移到确认按钮。
watch(
  () => confirmState.visible,
  (visible) => {
    if (visible) {
      focusConfirm()
    }
  },
)

onMounted(() => {
  window.addEventListener('keydown', handleKeydown, true)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', handleKeydown, true)
})
</script>

<template>
  <!-- 遮罩点击自身视为取消；弹窗内容点击不触发关闭。 -->
  <div
    v-if="confirmState.visible"
    class="modal-overlay"
    @click.self="resolveConfirm(false)"
  >
    <div
      class="modal-dialog"
      role="dialog"
      aria-modal="true"
      :aria-label="confirmState.title"
    >
      <h2 class="modal-title">{{ confirmState.title }}</h2>
      <p class="modal-message">{{ confirmState.message }}</p>
      <div class="modal-actions">
        <button class="btn btn-secondary" type="button" @click="resolveConfirm(false)">
          {{ confirmState.cancelText }}
        </button>
        <button
          ref="confirmButton"
          class="btn"
          :class="confirmState.danger ? 'btn-danger' : 'btn-primary'"
          type="button"
          @click="resolveConfirm(true)"
        >
          {{ confirmState.confirmText }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
/* 覆盖全屏的半透明遮罩，层级高于页面卡片与侧边栏。 */
.modal-overlay {
  position: fixed;
  inset: 0;
  z-index: 1000;
  background: rgba(15, 23, 42, 0.55);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
}

/* 弹窗主体：沿用全局主题变量，窄屏宽度自适应。 */
.modal-dialog {
  width: min(440px, 100%);
  background: var(--surface);
  color: var(--text);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.35);
  padding: 18px 20px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.modal-title {
  font-size: 16px;
  font-weight: 650;
}

.modal-message {
  color: var(--text);
  white-space: pre-wrap;
  word-break: break-word;
}

.modal-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  flex-wrap: wrap;
}
</style>
