<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">事件与投递</h1>
        <p class="mm-page-subtitle">实时查看新邮件事件、Webhook 推送记录与重试状态，支持失败条目一键重投</p>
      </div>
      <n-space align="center">
        <n-tag :type="sseConnected ? 'success' : 'default'" :bordered="false">
          {{ sseConnected ? 'SSE 实时流已连接' : '连接中' }}
        </n-tag>
        <n-button secondary :loading="loading" @click="load">刷新</n-button>
      </n-space>
    </div>

    <n-card size="small">
      <n-tabs type="line" animated>
        <n-tab-pane name="deliveries" tab="Webhook 投递记录">
          <n-space style="margin-bottom: 12px" align="center">
            <n-select
              v-model:value="statusFilter"
              clearable
              placeholder="按状态筛选"
              style="width: 160px"
              :options="statusOptions"
              @update:value="load"
            />
          </n-space>
          <n-data-table :columns="deliveryColumns" :data="deliveries" :loading="loading" :bordered="false" :scroll-x="920" />
        </n-tab-pane>

        <n-tab-pane name="events" tab="原始事件流">
          <n-data-table :columns="eventColumns" :data="events" :loading="loading" :bordered="false" :scroll-x="920" />
        </n-tab-pane>

        <n-tab-pane v-if="auth.demoMode" name="demo-inbox" tab="Demo Webhook 收件箱">
          <n-empty v-if="demoInbox.length === 0" description="等待模拟新邮件触发 Webhook 推送（每 45 秒自动生成一封）" />
          <n-collapse v-else>
            <n-collapse-item
              v-for="(item, idx) in demoInbox"
              :key="idx"
              :title="`${formatTime(item.received_at)} · ${item.event_id || 'webhook'}`"
              :name="String(idx)"
            >
              <template #header-extra>
                <n-tag v-if="item.signature_valid === true" size="small" type="success" :bordered="false">HMAC 签名有效</n-tag>
                <n-tag v-else-if="item.signature_valid === false" size="small" type="error" :bordered="false">签名无效</n-tag>
              </template>
              <pre class="mm-mono" style="margin: 0; white-space: pre-wrap; word-break: break-all; background: #f8fafc; padding: 12px; border-radius: 6px">{{ prettyJSON(item.body) }}</pre>
            </n-collapse-item>
          </n-collapse>
        </n-tab-pane>
      </n-tabs>
    </n-card>
  </div>
</template>

<script setup lang="ts">
import { h, onMounted, onUnmounted, ref } from 'vue'
import { NButton, NTag, useMessage, type DataTableColumns } from 'naive-ui'
import { apiRequest, type DeliveryRecord, type DemoWebhookItem, type EventRecord } from '../api'
import { useAuthStore } from '../stores/auth'

const auth = useAuthStore()
const message = useMessage()
const loading = ref(false)
const sseConnected = ref(false)
const statusFilter = ref<string | null>(null)
const events = ref<EventRecord[]>([])
const deliveries = ref<DeliveryRecord[]>([])
const demoInbox = ref<DemoWebhookItem[]>([])

let es: EventSource | null = null

const statusOptions = [
  { label: '已送达 (delivered)', value: 'delivered' },
  { label: '待重试 (pending)', value: 'pending' },
  { label: '永久失败 (failed)', value: 'failed' },
  { label: '死信 (dead)', value: 'dead' }
]

function formatTime(t: string): string {
  const d = new Date(t)
  return Number.isNaN(d.getTime()) ? t : d.toLocaleString()
}

function prettyJSON(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    return raw
  }
}

async function redeliver(row: DeliveryRecord) {
  try {
    await apiRequest(`/api/admin/deliveries/${row.id}/redeliver`, { method: 'POST' })
    message.success('已重新加入投递队列')
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '重投失败')
  }
}

const deliveryColumns: DataTableColumns<DeliveryRecord> = [
  { title: 'ID', key: 'id', width: 70 },
  { title: 'Event ID', key: 'event_id', width: 190, ellipsis: { tooltip: true } },
  { title: '目标', key: 'target_id', width: 140 },
  {
    title: '状态',
    key: 'status',
    width: 100,
    render: (row) => {
      const t = row.status === 'delivered' ? 'success' : row.status === 'pending' ? 'info' : 'error'
      return h(NTag, { size: 'small', type: t, bordered: false }, { default: () => row.status })
    }
  },
  { title: '尝试次数', key: 'attempts', width: 90 },
  { title: 'HTTP', key: 'last_status_code', width: 80 },
  { title: '错误/响应', key: 'last_error', ellipsis: { tooltip: true }, render: (row) => row.last_error || row.response_snippet || '-' },
  {
    title: '操作',
    key: 'actions',
    width: 100,
    render: (row) => h(NButton, { size: 'small', secondary: true, onClick: () => redeliver(row) }, { default: () => '重投' })
  }
]

const eventColumns: DataTableColumns<EventRecord> = [
  { title: 'Seq', key: 'seq', width: 80 },
  { title: '类型', key: 'type', width: 170 },
  { title: '账号', key: 'account_id', width: 130 },
  { title: 'Event ID', key: 'event_id', width: 190, ellipsis: { tooltip: true } },
  {
    title: '主题/详情',
    key: 'payload_json',
    ellipsis: { tooltip: true },
    render: (row) => {
      try {
        const p = JSON.parse(row.payload_json)
        if (p.message?.subject) return `${p.message.subject} (${p.message.from?.address || ''})`
        if (p.status_change) return `${p.status_change.old_status} → ${p.status_change.new_status}`
      } catch {
        // ignore
      }
      return row.payload_json
    }
  },
  { title: '时间', key: 'occurred_at', width: 170, render: (row) => formatTime(row.occurred_at) }
]

async function load() {
  loading.value = true
  try {
    const q = statusFilter.value ? `?status=${encodeURIComponent(statusFilter.value)}` : ''
    const reqs: Promise<unknown>[] = [
      apiRequest<{ events: EventRecord[] }>('/api/admin/events?limit=80').then((r) => (events.value = r.events || [])),
      apiRequest<{ deliveries: DeliveryRecord[] }>(`/api/admin/deliveries${q}`).then((r) => (deliveries.value = r.deliveries || []))
    ]
    if (auth.demoMode) {
      reqs.push(apiRequest<{ items: DemoWebhookItem[] }>('/api/admin/demo/inbox').then((r) => (demoInbox.value = r.items || [])))
    }
    await Promise.all(reqs)
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  load()
  if (typeof EventSource !== 'undefined') {
    es = new EventSource('/api/admin/stream')
    es.onopen = () => (sseConnected.value = true)
    es.onerror = () => (sseConnected.value = false)
    es.addEventListener('event', () => load())
    es.addEventListener('delivery', () => load())
    es.addEventListener('demo_webhook', () => load())
  }
})

onUnmounted(() => {
  es?.close()
})
</script>
