<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">运行日志</h1>
        <p class="mm-page-subtitle">实时查看内存环形缓冲中的最近 300 条系统与同步日志，无需 SSH 登录 NAS 查看容器输出</p>
      </div>
      <n-space align="center">
        <n-switch v-model:value="autoRefresh">
          <template #checked>自动刷新</template>
          <template #unchecked>手动刷新</template>
        </n-switch>
        <n-button secondary :loading="loading" @click="load">立即刷新</n-button>
      </n-space>
    </div>

    <n-card size="small">
      <n-space align="center" :wrap="true" style="margin-bottom: 14px">
        <n-select
          v-model:value="levelFilter"
          style="width: 150px"
          :options="levelOptions"
          @update:value="load"
        />
        <n-input
          v-model:value="keyword"
          clearable
          placeholder="按账号名 / 错误关键词过滤"
          style="width: 280px"
          @keyup.enter="load"
          @clear="load"
        />
        <n-button type="primary" :loading="loading" @click="load">筛选</n-button>
      </n-space>

      <n-data-table :columns="columns" :data="entries" :loading="loading" :bordered="false" :scroll-x="920" />
    </n-card>
  </div>
</template>

<script setup lang="ts">
import { h, onMounted, onUnmounted, ref, watch } from 'vue'
import { NTag, type DataTableColumns } from 'naive-ui'
import { apiRequest, type LogEntry } from '../api'

const loading = ref(false)
const autoRefresh = ref(true)
const levelFilter = ref('ALL')
const keyword = ref('')
const entries = ref<LogEntry[]>([])

let timer: number | null = null

const levelOptions = [
  { label: '全部级别', value: 'ALL' },
  { label: 'INFO', value: 'INFO' },
  { label: 'WARN 及以上', value: 'WARN' },
  { label: '仅 ERROR', value: 'ERROR' }
]

function levelType(lvl: string): 'info' | 'warning' | 'error' | 'default' {
  const u = lvl.toUpperCase()
  if (u === 'ERROR') return 'error'
  if (u === 'WARN') return 'warning'
  if (u === 'INFO') return 'info'
  return 'default'
}

function formatTime(t: string): string {
  const d = new Date(t)
  return Number.isNaN(d.getTime()) ? t : d.toLocaleString()
}

function formatAttrs(attrs?: Record<string, string>): string {
  if (!attrs) return ''
  return Object.entries(attrs)
    .map(([k, v]) => `${k}=${v}`)
    .join('  ')
}

const columns: DataTableColumns<LogEntry> = [
  { title: '时间', key: 'time', width: 170, render: (r) => formatTime(r.time) },
  {
    title: '级别',
    key: 'level',
    width: 86,
    render: (r) => h(NTag, { size: 'small', type: levelType(r.level), bordered: false }, { default: () => r.level })
  },
  { title: '消息', key: 'msg', width: 260, ellipsis: { tooltip: true } },
  {
    title: '详情字段',
    key: 'attrs',
    minWidth: 360,
    render: (r) =>
      h(
        'span',
        { class: 'mm-mono', style: 'color: #4b5563; word-break: break-all' },
        formatAttrs(r.attrs) || '-'
      )
  }
]

async function load() {
  loading.value = true
  try {
    const params = new URLSearchParams()
    params.set('limit', '200')
    if (levelFilter.value !== 'ALL') params.set('level', levelFilter.value)
    if (keyword.value.trim()) params.set('q', keyword.value.trim())
    const res = await apiRequest<{ entries: LogEntry[] }>(`/api/admin/logs?${params.toString()}`)
    entries.value = res.entries || []
  } finally {
    loading.value = false
  }
}

function syncTimer() {
  if (timer !== null) {
    window.clearInterval(timer)
    timer = null
  }
  if (autoRefresh.value) {
    timer = window.setInterval(() => {
      void load()
    }, 5000)
  }
}

watch(autoRefresh, syncTimer)

onMounted(() => {
  void load()
  syncTimer()
})

onUnmounted(() => {
  if (timer !== null) {
    window.clearInterval(timer)
    timer = null
  }
})
</script>
