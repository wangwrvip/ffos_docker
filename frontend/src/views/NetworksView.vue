<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { api, errorMessage } from '../api'
import { askConfirm } from '../confirm'
import type { CreateNetworkRequest, NetworkSummary } from '../types'

/** 网络列表与页面级提示状态。 */
const networks = ref<NetworkSummary[]>([])
const loading = ref(false)
const error = ref('')
const notice = ref('')
/** 正在删除的网络 id。 */
const deletingId = ref('')
/** 新建网络表单状态与输入。 */
const creating = ref(false)
const formError = ref('')
const form = reactive<CreateNetworkRequest>({
  name: '',
  driver: 'bridge',
  subnet: '',
})

/** 支持的驱动选项，与后端 validNetworkDriver 的白名单一致。 */
const drivers = ['bridge', 'overlay', 'macvlan', 'ipvlan']

/** 加载网络列表。 */
async function load(): Promise<void> {
  loading.value = true
  try {
    networks.value = await api<NetworkSummary[]>('networks')
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    loading.value = false
  }
}

/** 创建网络：POST /api/networks {name, driver, subnet}。 */
async function createNetwork(): Promise<void> {
  formError.value = ''
  error.value = ''
  notice.value = ''
  const name = form.name.trim()
  if (name === '') {
    formError.value = '请输入网络名称'
    return
  }
  const req: CreateNetworkRequest = {
    name,
    driver: form.driver,
    subnet: form.subnet.trim(),
  }
  creating.value = true
  try {
    await api<{ id: string }>('networks', { method: 'POST', body: req })
    notice.value = `网络 ${name} 创建成功`
    form.name = ''
    form.driver = 'bridge'
    form.subnet = ''
    await load()
  } catch (err) {
    formError.value = errorMessage(err)
  } finally {
    creating.value = false
  }
}

/** 删除网络：DELETE /api/networks/{id}，需用户确认。 */
async function removeNetwork(n: NetworkSummary): Promise<void> {
  if (deletingId.value !== '') return
  if (
    !(await askConfirm(`确认删除网络「${n.name}」？`, {
      title: '删除网络',
      confirmText: '删除',
      danger: true,
    }))
  ) {
    return
  }
  deletingId.value = n.id
  error.value = ''
  notice.value = ''
  try {
    await api(`networks/${encodeURIComponent(n.id)}`, { method: 'DELETE' })
    notice.value = `网络 ${n.name} 已删除`
    await load()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    deletingId.value = ''
  }
}

onMounted(() => {
  void load()
})
</script>

<template>
  <section class="page">
    <header class="page-header">
      <div>
        <h1 class="page-title">网络</h1>
        <p class="page-subtitle">查看、创建与删除 Docker 网络</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-secondary" type="button" :disabled="loading" @click="load">刷新</button>
      </div>
    </header>

    <div v-if="error" class="alert alert-error">{{ error }}</div>
    <div v-if="notice" class="alert alert-success">{{ notice }}</div>

    <form class="card form-card" @submit.prevent="createNetwork">
      <h2 class="card-title">创建网络</h2>
      <div v-if="formError" class="alert alert-error">{{ formError }}</div>
      <div class="form-grid">
        <label class="field">
          <span class="field-label">网络名称 *</span>
          <input v-model="form.name" class="input" type="text" placeholder="my-network" required />
        </label>
        <label class="field">
          <span class="field-label">驱动</span>
          <select v-model="form.driver" class="input">
            <option v-for="d in drivers" :key="d" :value="d">{{ d }}</option>
          </select>
        </label>
        <label class="field">
          <span class="field-label">子网（可选，CIDR）</span>
          <input v-model="form.subnet" class="input" type="text" placeholder="172.20.0.0/16" />
        </label>
      </div>
      <div class="form-actions">
        <button class="btn btn-primary" type="submit" :disabled="creating">
          {{ creating ? '创建中…' : '创建' }}
        </button>
      </div>
    </form>

    <div class="card table-card">
      <div v-if="loading && networks.length === 0" class="empty">加载中…</div>
      <div v-else-if="networks.length === 0" class="empty">暂无网络</div>
      <div v-else class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th>名称</th>
              <th>驱动</th>
              <th>作用域</th>
              <th>子网</th>
              <th>网关</th>
              <th>容器数</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="n in networks" :key="n.id">
              <td>
                <div>{{ n.name }}</div>
                <div class="mono muted small">{{ n.id.slice(0, 12) }}</div>
              </td>
              <td>{{ n.driver }}</td>
              <td>{{ n.scope }}</td>
              <td class="mono small">{{ n.subnet || '-' }}</td>
              <td class="mono small">{{ n.gateway || '-' }}</td>
              <td>{{ n.containers }}</td>
              <td>
                <button
                  class="btn btn-small btn-danger"
                  type="button"
                  :disabled="deletingId === n.id"
                  @click="removeNetwork(n)"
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
