<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">系统概览</h1>
        <p class="mm-page-subtitle">实时查看邮箱连接状态、近 24 小时事件与 Webhook 投递健康度</p>
      </div>
      <n-space>
        <n-button secondary :loading="loading" @click="load">刷新数据</n-button>
        <n-button type="primary" @click="$router.push({ name: 'accounts' })">管理邮箱</n-button>
      </n-space>
    </div>

    <div class="mm-equal-grid" style="grid-template-columns: repeat(auto-fit, minmax(210px, 1fr))">
      <n-card size="small" title="近 24 小时事件">
        <n-statistic :value="stats.events_24h" />
        <div style="font-size: 12px; color: #6b7280; margin-top: 6px">已索引邮件总数：{{ stats.total_messages }}</div>
      </n-card>
      <n-card size="small" title="投递成功 (24h)">
        <n-statistic :value="stats.deliveries_delivered_24h" />
        <div style="font-size: 12px; color: #6b7280; margin-top: 6px">待重试队列：{{ stats.deliveries_pending }}</div>
      </n-card>
      <n-card size="small" title="失败 / 死信 (24h)">
        <n-statistic :value="stats.deliveries_failed_24h" />
        <div style="font-size: 12px; color: #6b7280; margin-top: 6px">可在事件与投递页手动重投</div>
      </n-card>
      <n-card size="small" title="运行资源占用">
        <n-statistic :value="runtimeInfo.sys_mb.toFixed(1)" suffix="MB" />
        <div style="font-size: 12px; color: #6b7280; margin-top: 6px">
          堆 {{ runtimeInfo.alloc_mb.toFixed(1) }} MB · {{ runtimeInfo.goroutines }} goroutines
        </div>
      </n-card>
    </div>

    <n-card title="邮箱实时连接状态" size="small">
      <template #header-extra>
        <n-tag size="small" :type="sseConnected ? 'success' : 'default'" :bordered="false">
          {{ sseConnected ? 'SSE 实时已连接' : '轮询模式' }}
        </n-tag>
      </template>
      <n-empty v-if="accounts.length === 0" description="尚未添加邮箱账号" />
      <div v-else class="mm-equal-grid" style="grid-template-columns: repeat(auto-fill, minmax(290px, 1fr))">
        <n-card v-for="acc in accounts" :key="acc.id" size="small" embedded>
          <div style="display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px">
            <strong style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap">{{ acc.display_name || acc.id }}</strong>
            <n-tag size="small" :type="statusTagType(acc.status)" :bordered="false">{{ statusLabel(acc.status) }}</n-tag>
          </div>
          <div class="mm-mono" style="color: #4b5563; margin-bottom: 6px">{{ acc.email }}</div>
          <div style="display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 6px">
            <n-tag size="tiny" :bordered="false">{{ acc.preset.toUpperCase() }}</n-tag>
            <n-tag size="tiny" :type="acc.allow_send ? 'info' : 'default'" :bordered="false">
              发信: {{ acc.allow_send ? '开' : '关' }}
            </n-tag>
            <n-tag size="tiny" :type="acc.allow_delete ? 'warning' : 'default'" :bordered="false">
              删信: {{ acc.allow_delete ? '开' : '关' }}
            </n-tag>
          </div>
          <div v-if="acc.last_error" style="font-size: 12px; color: #dc2626; word-break: break-all">
            {{ acc.last_error }}
          </div>
          <div v-else style="font-size: 12px; color: #6b7280">
            已索引 {{ acc.message_count ?? 0 }} 封 · 最近同步：{{ acc.last_sync_at ? formatTime(acc.last_sync_at) : '等待首次同步' }}
          </div>
        </n-card>
      </div>
    </n-card>
  </div>
</template>

<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { apiRequest, type Account } from '../api'

const loading = ref(false)
const sseConnected = ref(false)
const accounts = ref<Account[]>([])
const stats = ref({
  events_24h: 0,
  deliveries_delivered_24h: 0,
  deliveries_failed_24h: 0,
  deliveries_pending: 0,
  total_messages: 0
})
const runtimeInfo = ref({ alloc_mb: 0, sys_mb: 0, goroutines: 0, uptime_sec: 0 })

let es: EventSource | null = null

function statusTagType(s: string): 'success' | 'info' | 'warning' | 'error' | 'default' {
  switch (s) {
    case 'idle':
    case 'connected':
      return 'success'
    case 'polling':
    case 'starting':
      return 'info'
    case 'reconnecting':
      return 'warning'
    case 'auth_error':
      return 'error'
    default:
      return 'default'
  }
}

function statusLabel(s: string): string {
  const m: Record<string, string> = {
    idle: 'IDLE 实时监听',
    polling: '轮询中',
    reconnecting: '重连中',
    auth_error: '认证失败',
    disabled: '已停用',
    starting: '启动中'
  }
  return m[s] || s
}

function formatTime(t: string): string {
  const d = new Date(t)
  return Number.isNaN(d.getTime()) ? t : d.toLocaleString()
}

async function load() {
  loading.value = true
  try {
    const res = await apiRequest<{
      accounts: Account[]
      stats: typeof stats.value
      runtime: typeof runtimeInfo.value
    }>('/api/admin/overview')
    accounts.value = res.accounts || []
    stats.value = res.stats || stats.value
    runtimeInfo.value = res.runtime || runtimeInfo.value
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  load()
  if (typeof EventSource !== 'undefined') {
    es = new EventSource('/api/admin/stream')
    es.onopen = () => {
      sseConnected.value = true
    }
    es.onerror = () => {
      sseConnected.value = false
    }
    es.addEventListener('account_status', () => {
      load()
    })
    es.addEventListener('event', () => {
      load()
    })
    es.addEventListener('delivery', () => {
      load()
    })
  }
})

onUnmounted(() => {
  es?.close()
})
</script>
