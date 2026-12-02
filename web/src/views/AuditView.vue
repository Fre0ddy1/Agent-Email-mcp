<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">审计日志</h1>
        <p class="mm-page-subtitle">记录所有 Agent 发起的写操作（发信、回复、标记、移动、删信）及权限拦截记录</p>
      </div>
      <n-space>
        <n-select
          v-model:value="toolFilter"
          clearable
          placeholder="按工具筛选"
          style="width: 170px"
          :options="toolOptions"
          @update:value="load"
        />
        <n-button secondary :loading="loading" @click="load">刷新</n-button>
      </n-space>
    </div>

    <n-card size="small">
      <n-data-table :columns="columns" :data="logs" :loading="loading" :bordered="false" :scroll-x="860" />
    </n-card>
  </div>
</template>

<script setup lang="ts">
import { h, onMounted, ref } from 'vue'
import { NTag, type DataTableColumns } from 'naive-ui'
import { apiRequest, type AuditRecord } from '../api'

const loading = ref(false)
const toolFilter = ref<string | null>(null)
const logs = ref<AuditRecord[]>([])

const toolOptions = [
  { label: 'send_message', value: 'send_message' },
  { label: 'reply_message', value: 'reply_message' },
  { label: 'delete_messages', value: 'delete_messages' },
  { label: 'move_messages', value: 'move_messages' },
  { label: 'mark_messages', value: 'mark_messages' }
]

const columns: DataTableColumns<AuditRecord> = [
  { title: '时间', key: 'created_at', width: 170, render: (r) => new Date(r.created_at).toLocaleString() },
  { title: 'Agent', key: 'token_name', width: 130 },
  { title: '工具', key: 'tool', width: 140 },
  { title: '账号', key: 'account_id', width: 120 },
  { title: '参数摘要', key: 'args_summary', minWidth: 200, ellipsis: { tooltip: true } },
  {
    title: '结果',
    key: 'result_status',
    width: 100,
    render: (r) => {
      const t = r.result_status === 'ok' ? 'success' : r.result_status === 'denied' ? 'warning' : 'error'
      return h(NTag, { size: 'small', type: t, bordered: false }, { default: () => r.error_code || r.result_status })
    }
  }
]

async function load() {
  loading.value = true
  try {
    const q = toolFilter.value ? `?tool=${encodeURIComponent(toolFilter.value)}` : ''
    const res = await apiRequest<{ audit_logs: AuditRecord[] }>(`/api/admin/audit${q}`)
    logs.value = res.audit_logs || []
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>
