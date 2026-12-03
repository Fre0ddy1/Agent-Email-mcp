<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">邮件索引</h1>
        <p class="mm-page-subtitle">浏览并全文检索本地已索引的邮件元数据，点击任意条目按需拉取完整正文与附件信息</p>
      </div>
      <n-space>
        <n-button secondary :loading="loading" @click="reloadFirstPage">刷新</n-button>
      </n-space>
    </div>

    <n-card size="small">
      <n-space align="center" :wrap="true" style="margin-bottom: 14px">
        <n-select
          v-model:value="filters.account_id"
          clearable
          placeholder="全部邮箱账号"
          style="width: 210px"
          :options="accountOptions"
          @update:value="onAccountChange"
        />
        <n-select
          v-model:value="filters.folder"
          clearable
          placeholder="全部文件夹"
          style="width: 170px"
          :options="folderOptions"
          @update:value="reloadFirstPage"
        />
        <n-input
          v-model:value="filters.q"
          clearable
          placeholder="关键词全文搜索（主题/发件人/正文）"
          style="width: 280px"
          @keyup.enter="reloadFirstPage"
          @clear="reloadFirstPage"
        />
        <n-checkbox v-model:checked="filters.unread" @update:checked="reloadFirstPage">仅未读</n-checkbox>
        <n-checkbox v-model:checked="filters.has_attachment" @update:checked="reloadFirstPage">仅含附件</n-checkbox>
        <n-button type="primary" :loading="loading" @click="reloadFirstPage">搜索</n-button>
        <n-button secondary @click="resetFilters">重置</n-button>
      </n-space>

      <n-data-table
        :columns="columns"
        :data="messages"
        :loading="loading"
        :bordered="false"
        :scroll-x="960"
        :row-props="rowProps"
      />

      <div style="display: flex; justify-content: space-between; align-items: center; margin-top: 14px">
        <span style="font-size: 13px; color: #6b7280">
          当前第 {{ cursorStack.length + 1 }} 页 · 本页显示 {{ messages.length }} 封
        </span>
        <n-space>
          <n-button size="small" secondary :disabled="cursorStack.length === 0 || loading" @click="prevPage">上一页</n-button>
          <n-button size="small" secondary :disabled="!nextCursor || loading" @click="nextPage">下一页</n-button>
        </n-space>
      </div>
    </n-card>

    <n-drawer v-model:show="drawerOpen" :width="720" placement="right" style="max-width: 95vw">
      <n-drawer-content :title="activeMsg?.subject || '(无主题)'" closable>
        <n-spin :show="detailLoading">
          <template v-if="activeMsg">
            <n-descriptions bordered :column="2" size="small" label-placement="left" style="margin-bottom: 14px">
              <n-descriptions-item label="发件人" :span="2">
                {{ formatAddr(activeMsg.from) }}
              </n-descriptions-item>
              <n-descriptions-item label="收件人" :span="2">
                {{ (activeMsg.to || []).map(formatAddr).join(', ') || '-' }}
              </n-descriptions-item>
              <n-descriptions-item v-if="activeMsg.cc && activeMsg.cc.length > 0" label="抄送" :span="2">
                {{ activeMsg.cc.map(formatAddr).join(', ') }}
              </n-descriptions-item>
              <n-descriptions-item label="账号 / 文件夹">
                {{ activeMsg.account_id }} / {{ activeMsg.folder }}
              </n-descriptions-item>
              <n-descriptions-item label="时间">
                {{ formatTime(activeMsg.date) }}
              </n-descriptions-item>
              <n-descriptions-item label="索引 ID / UID">
                <span class="mm-mono">{{ activeMsg.id }} · UID {{ activeMsg.uid }}</span>
              </n-descriptions-item>
              <n-descriptions-item label="大小">
                {{ formatBytes(activeMsg.size) }}
              </n-descriptions-item>
            </n-descriptions>

            <n-alert v-if="detail?.body_error" type="warning" style="margin-bottom: 12px">
              实时拉取上游正文失败（以下展示本地索引摘要）：{{ detail.body_error }}
            </n-alert>

            <div v-if="(detail?.attachments || []).length > 0" style="margin-bottom: 14px">
              <div style="font-size: 13px; font-weight: 600; margin-bottom: 6px">附件（{{ detail?.attachments.length }}）</div>
              <n-space :size="6" :wrap="true">
                <n-tag v-for="att in detail?.attachments" :key="att.part_id" size="small" type="info" :bordered="false">
                  {{ att.filename }} ({{ formatBytes(att.size) }})
                </n-tag>
              </n-space>
            </div>

            <n-tabs v-model:value="bodyTab" type="line" animated>
              <n-tab-pane name="text" tab="纯文本">
                <pre
                  style="margin: 0; white-space: pre-wrap; word-break: break-word; font-family: inherit; font-size: 13px; line-height: 1.65; background: #f8fafc; padding: 14px; border-radius: 8px; max-height: 55vh; overflow: auto"
                >{{ detail?.text_body || activeMsg.snippet || '(无正文内容)' }}</pre>
              </n-tab-pane>
              <n-tab-pane v-if="detail?.html_body" name="html" tab="HTML 预览">
                <iframe
                  sandbox=""
                  :srcdoc="detail.html_body"
                  style="width: 100%; height: 55vh; border: 1px solid #e5e7eb; border-radius: 8px; background: #ffffff"
                />
              </n-tab-pane>
              <n-tab-pane name="headers" tab="原始邮件头">
                <pre
                  class="mm-mono"
                  style="margin: 0; white-space: pre-wrap; word-break: break-all; background: #f8fafc; padding: 12px; border-radius: 8px; max-height: 55vh; overflow: auto"
                >{{ detail?.raw_headers || '(未获取到原始邮件头)' }}</pre>
              </n-tab-pane>
            </n-tabs>
          </template>
        </n-spin>
      </n-drawer-content>
    </n-drawer>
  </div>
</template>

<script setup lang="ts">
import { computed, h, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import { NButton, NSpace, NTag, useMessage, type DataTableColumns } from 'naive-ui'
import {
  apiRequest,
  type Account,
  type FolderInfo,
  type IndexedMessage,
  type MailAddress,
  type MessageDetailResponse
} from '../api'

const route = useRoute()
const message = useMessage()

const loading = ref(false)
const detailLoading = ref(false)
const accounts = ref<Account[]>([])
const folders = ref<FolderInfo[]>([])
const messages = ref<IndexedMessage[]>([])
const nextCursor = ref('')
const cursorStack = ref<string[]>([])
const currentCursor = ref('')

const drawerOpen = ref(false)
const activeMsg = ref<IndexedMessage | null>(null)
const detail = ref<MessageDetailResponse | null>(null)
const bodyTab = ref<'text' | 'html' | 'headers'>('text')

const filters = ref({
  account_id: null as string | null,
  folder: null as string | null,
  q: '',
  unread: false,
  has_attachment: false
})

const accountOptions = computed(() =>
  accounts.value.map((a) => ({
    label: `${a.display_name || a.id} (${a.message_count ?? 0})`,
    value: a.id
  }))
)

const folderOptions = computed(() => {
  if (folders.value.length > 0) {
    return folders.value.map((f) => ({
      label: `${f.name} (${f.indexed_count}/${f.num_messages})`,
      value: f.name
    }))
  }
  return [{ label: 'INBOX', value: 'INBOX' }]
})

function formatAddr(a?: MailAddress): string {
  if (!a) return '-'
  if (a.name && a.address) return `${a.name} <${a.address}>`
  return a.address || a.name || '-'
}

function formatTime(t: string): string {
  const d = new Date(t)
  return Number.isNaN(d.getTime()) ? t : d.toLocaleString()
}

function formatBytes(n: number): string {
  if (!n || n <= 0) return '0 B'
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / (1024 * 1024)).toFixed(2)} MB`
}

async function loadFoldersFor(accountId: string | null) {
  if (!accountId) {
    folders.value = []
    return
  }
  try {
    const res = await apiRequest<{ folders: FolderInfo[] }>(`/api/admin/accounts/${encodeURIComponent(accountId)}/folders`)
    folders.value = res.folders || []
  } catch {
    folders.value = []
  }
}

async function onAccountChange(val: string | null) {
  filters.value.folder = null
  await loadFoldersFor(val)
  await reloadFirstPage()
}

async function fetchMessages(cursor: string) {
  loading.value = true
  try {
    const params = new URLSearchParams()
    params.set('limit', '30')
    if (filters.value.account_id) params.set('account_id', filters.value.account_id)
    if (filters.value.folder) params.set('folder', filters.value.folder)
    if (filters.value.q.trim()) params.set('q', filters.value.q.trim())
    if (filters.value.unread) params.set('unread', '1')
    if (filters.value.has_attachment) params.set('has_attachment', '1')
    if (cursor) params.set('cursor', cursor)

    const res = await apiRequest<{ messages: IndexedMessage[]; next_cursor: string }>(
      `/api/admin/messages?${params.toString()}`
    )
    messages.value = res.messages || []
    nextCursor.value = res.next_cursor || ''
    currentCursor.value = cursor
  } catch (e) {
    message.error(e instanceof Error ? e.message : '加载邮件索引失败')
  } finally {
    loading.value = false
  }
}

async function reloadFirstPage() {
  cursorStack.value = []
  await fetchMessages('')
}

async function nextPage() {
  if (!nextCursor.value) return
  cursorStack.value.push(currentCursor.value)
  await fetchMessages(nextCursor.value)
}

async function prevPage() {
  if (cursorStack.value.length === 0) return
  const prev = cursorStack.value.pop() || ''
  await fetchMessages(prev)
}

async function resetFilters() {
  filters.value = { account_id: null, folder: null, q: '', unread: false, has_attachment: false }
  folders.value = []
  await reloadFirstPage()
}

async function openDetail(row: IndexedMessage) {
  activeMsg.value = row
  detail.value = null
  bodyTab.value = 'text'
  drawerOpen.value = true
  detailLoading.value = true
  try {
    const res = await apiRequest<MessageDetailResponse>(`/api/admin/messages/${encodeURIComponent(row.id)}`)
    detail.value = res
    if (res.message) activeMsg.value = res.message
  } catch (e) {
    message.error(e instanceof Error ? e.message : '读取邮件正文失败')
  } finally {
    detailLoading.value = false
  }
}

const rowProps = (row: IndexedMessage) => ({
  style: 'cursor: pointer',
  onClick: () => openDetail(row)
})

const columns: DataTableColumns<IndexedMessage> = [
  {
    title: '状态',
    key: 'status',
    width: 96,
    render: (row) =>
      h(NSpace, { size: 4 }, {
        default: () => [
          h(
            NTag,
            { size: 'tiny', type: row.is_unread ? 'info' : 'default', bordered: false },
            { default: () => (row.is_unread ? '未读' : '已读') }
          ),
          row.has_attachments
            ? h(NTag, { size: 'tiny', type: 'warning', bordered: false }, { default: () => '附件' })
            : null
        ]
      })
  },
  {
    title: '发件人',
    key: 'from',
    width: 190,
    ellipsis: { tooltip: true },
    render: (row) => row.from?.name || row.from?.address || '-'
  },
  {
    title: '主题与摘要',
    key: 'subject',
    minWidth: 300,
    render: (row) =>
      h('div', { style: 'overflow: hidden' }, [
        h(
          'div',
          {
            style: `font-weight: ${row.is_unread ? 600 : 400}; overflow: hidden; text-overflow: ellipsis; white-space: nowrap`
          },
          row.subject || '(无主题)'
        ),
        h(
          'div',
          {
            style: 'font-size: 12px; color: #6b7280; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; margin-top: 2px'
          },
          row.snippet || ''
        )
      ])
  },
  {
    title: '账号 / 文件夹',
    key: 'account_id',
    width: 170,
    ellipsis: { tooltip: true },
    render: (row) => `${row.account_id} · ${row.folder}`
  },
  {
    title: '时间',
    key: 'date',
    width: 165,
    render: (row) => formatTime(row.date)
  },
  {
    title: '操作',
    key: 'actions',
    width: 96,
    render: (row) =>
      h(
        NButton,
        {
          size: 'small',
          secondary: true,
          onClick: (e: MouseEvent) => {
            e.stopPropagation()
            openDetail(row)
          }
        },
        { default: () => '查看正文' }
      )
  }
]

onMounted(async () => {
  try {
    const res = await apiRequest<{ accounts: Account[] }>('/api/admin/accounts')
    accounts.value = res.accounts || []
  } catch {
    accounts.value = []
  }
  const qAcc = typeof route.query.account_id === 'string' ? route.query.account_id : null
  if (qAcc) {
    filters.value.account_id = qAcc
    await loadFoldersFor(qAcc)
  }
  await reloadFirstPage()
})
</script>
