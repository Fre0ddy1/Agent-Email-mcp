<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">邮箱账号</h1>
        <p class="mm-page-subtitle">配置 QQ / 163 / 126 / iCloud / 阿里云或自定义 IMAP/SMTP 账号，支持实时同步、历史全量重扫与发信实测</p>
      </div>
      <n-space>
        <n-button secondary :loading="loading" @click="load">刷新</n-button>
        <n-button type="primary" @click="openCreate">添加邮箱账号</n-button>
      </n-space>
    </div>

    <n-card size="small">
      <n-data-table :columns="columns" :data="accounts" :loading="loading" :bordered="false" :scroll-x="1080" />
    </n-card>

    <!-- Create / Edit Account Modal -->
    <n-modal v-model:show="showModal" preset="card" :title="editing ? '编辑邮箱账号' : '添加邮箱账号'" style="width: 700px; max-width: 95vw">
      <n-form label-placement="left" label-width="136">
        <n-form-item label="邮箱服务商预设">
          <n-select v-model:value="form.preset" :options="presetOptions" @update:value="applyPreset" />
        </n-form-item>
        <n-alert v-if="currentPresetNote" type="info" :show-icon="true" style="margin-bottom: 16px">
          {{ currentPresetNote }}
        </n-alert>
        <n-form-item label="账号 ID">
          <n-input v-model:value="form.id" :disabled="editing" placeholder="如 qq-main（留空自动生成）" />
        </n-form-item>
        <n-form-item label="邮箱地址">
          <n-input v-model:value="form.email" placeholder="user@qq.com" @blur="onEmailBlur" />
        </n-form-item>
        <n-form-item label="显示名称">
          <n-input v-model:value="form.display_name" placeholder="例如：个人 QQ 邮箱" />
        </n-form-item>
        <n-form-item label="登录用户名">
          <n-input v-model:value="form.username" placeholder="默认同邮箱地址" />
        </n-form-item>
        <n-form-item label="授权码 / 专用密码">
          <n-input
            v-model:value="form.password"
            type="password"
            show-password-on="click"
            :placeholder="editing ? '留空表示不修改已保存的加密凭据' : '填写客户端授权码或 App 专用密码'"
          />
        </n-form-item>
        <n-grid :cols="3" :x-gap="12">
          <n-gi>
            <n-form-item label="IMAP 主机" label-placement="top">
              <n-input v-model:value="form.imap_host" placeholder="imap.qq.com" />
            </n-form-item>
          </n-gi>
          <n-gi>
            <n-form-item label="IMAP 端口" label-placement="top">
              <n-input-number v-model:value="form.imap_port" style="width: 100%" />
            </n-form-item>
          </n-gi>
          <n-gi>
            <n-form-item label="IMAP TLS" label-placement="top">
              <n-select v-model:value="form.imap_tls" :options="tlsOptions" />
            </n-form-item>
          </n-gi>
        </n-grid>
        <n-grid :cols="3" :x-gap="12">
          <n-gi>
            <n-form-item label="SMTP 主机" label-placement="top">
              <n-input v-model:value="form.smtp_host" placeholder="smtp.qq.com" />
            </n-form-item>
          </n-gi>
          <n-gi>
            <n-form-item label="SMTP 端口" label-placement="top">
              <n-input-number v-model:value="form.smtp_port" style="width: 100%" />
            </n-form-item>
          </n-gi>
          <n-gi>
            <n-form-item label="SMTP TLS" label-placement="top">
              <n-select v-model:value="form.smtp_tls" :options="tlsOptions" />
            </n-form-item>
          </n-gi>
        </n-grid>
        <n-form-item label="额外轮询文件夹">
          <div style="width: 100%; display: flex; gap: 8px; align-items: flex-start">
            <n-select
              v-model:value="form.poll_folders"
              multiple
              filterable
              tag
              clearable
              :options="editFolderOptions"
              placeholder="留空仅同步 INBOX；可下拉勾选或输入文件夹名"
              style="flex: 1"
            />
            <n-button
              v-if="editing"
              secondary
              :loading="loadingFolders"
              @click="loadAccountFolders(form.id, true)"
            >
              刷新文件夹
            </n-button>
          </div>
        </n-form-item>
        <n-form-item label="安全与同步开关">
          <n-space>
            <n-checkbox v-model:checked="form.enabled">启用同步</n-checkbox>
            <n-checkbox v-model:checked="form.allow_send">允许 Agent 发信</n-checkbox>
            <n-checkbox v-model:checked="form.allow_delete">允许 Agent 删信</n-checkbox>
            <n-checkbox v-model:checked="form.save_sent_copy">发信后保存已发送副本</n-checkbox>
          </n-space>
        </n-form-item>
      </n-form>
      <template #footer>
        <n-space justify="end">
          <n-button secondary @click="showModal = false">取消</n-button>
          <n-button secondary :loading="testingDraft" @click="testDraft">测试连接</n-button>
          <n-button type="primary" :loading="saving" @click="saveAccount">保存</n-button>
        </n-space>
      </template>
    </n-modal>

    <!-- Historical Rebaseline Modal -->
    <n-modal v-model:show="showRebaselineModal" preset="card" :title="`重扫历史邮件 - ${rebaselineTarget?.email || ''}`" style="width: 540px; max-width: 95vw">
      <n-alert type="info" style="margin-bottom: 14px">
        历史重扫将在后台以 50 封/批流式拉取并实时落库，自动跳过本地已索引邮件，且<strong>不会误触发 Webhook 推送</strong>。
      </n-alert>
      <n-form label-placement="left" label-width="110">
        <n-form-item label="回扫时间范围">
          <n-select v-model:value="rebaselineForm.days" :options="rebaselineRangeOptions" />
        </n-form-item>
        <n-form-item label="指定文件夹">
          <n-select
            v-model:value="rebaselineForm.folders"
            multiple
            clearable
            :options="rebaselineFolderOptions"
            placeholder="留空默认重扫 INBOX 及已配置的额外轮询文件夹"
          />
        </n-form-item>
      </n-form>
      <template #footer>
        <n-space justify="end">
          <n-button secondary @click="showRebaselineModal = false">取消</n-button>
          <n-button type="primary" :loading="rebaselining" @click="startRebaseline">开始后台重扫</n-button>
        </n-space>
      </template>
    </n-modal>

    <!-- Test SMTP Send Modal -->
    <n-modal v-model:show="showTestSendModal" preset="card" :title="`SMTP 发信实测 - ${testSendTarget?.email || ''}`" style="width: 480px; max-width: 95vw">
      <n-form label-placement="left" label-width="96">
        <n-form-item label="测试收件人">
          <n-input v-model:value="testSendTo" placeholder="留空默认发送到本账号邮箱" />
        </n-form-item>
      </n-form>
      <template #footer>
        <n-space justify="end">
          <n-button secondary @click="showTestSendModal = false">取消</n-button>
          <n-button type="primary" :loading="sendingTest" @click="runTestSend">发送测试邮件</n-button>
        </n-space>
      </template>
    </n-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, h, onMounted, onUnmounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import {
  NButton,
  NDropdown,
  NPopconfirm,
  NSpace,
  NSwitch,
  NTag,
  NTooltip,
  useMessage,
  type DataTableColumns
} from 'naive-ui'
import { apiRequest, type Account, type FolderInfo, type Preset, type SyncProgress } from '../api'

const router = useRouter()
const message = useMessage()

const loading = ref(false)
const saving = ref(false)
const testingDraft = ref(false)
const testingId = ref('')
const syncingId = ref('')
const loadingFolders = ref(false)

const accounts = ref<Account[]>([])
const presets = ref<Preset[]>([])
const progressMap = ref<Record<string, SyncProgress>>({})
const editFolders = ref<FolderInfo[]>([])

const showModal = ref(false)
const editing = ref(false)

const showRebaselineModal = ref(false)
const rebaselineTarget = ref<Account | null>(null)
const rebaselineFolders = ref<FolderInfo[]>([])
const rebaselining = ref(false)
const rebaselineForm = ref({
  days: 0,
  folders: [] as string[]
})

const showTestSendModal = ref(false)
const testSendTarget = ref<Account | null>(null)
const testSendTo = ref('')
const sendingTest = ref(false)

let es: EventSource | null = null

const tlsOptions = [
  { label: '隐式 TLS (SSL)', value: 'tls' },
  { label: 'STARTTLS', value: 'starttls' },
  { label: '明文 (仅本地测试)', value: 'plain' }
]

const rebaselineRangeOptions = [
  { label: '按「系统设置 → 全文索引天数」', value: 0 },
  { label: '最近 180 天', value: 180 },
  { label: '最近 1 年（365 天）', value: 365 },
  { label: '全部历史邮件（不限天数）', value: -1 }
]

const defaultForm = () => ({
  id: '',
  email: '',
  display_name: '',
  preset: 'qq',
  imap_host: 'imap.qq.com',
  imap_port: 993,
  imap_tls: 'tls',
  smtp_host: 'smtp.qq.com',
  smtp_port: 465,
  smtp_tls: 'tls',
  username: '',
  password: '',
  poll_folders: [] as string[],
  save_sent_copy: false,
  allow_send: true,
  allow_delete: true,
  idle_refresh_sec: 540,
  poll_interval_sec: 600,
  enabled: true
})

const form = ref(defaultForm())

const presetOptions = computed(() =>
  presets.value.map((p) => ({ label: p.label, value: p.id }))
)

const currentPresetNote = computed(() => {
  const p = presets.value.find((item) => item.id === form.value.preset)
  return p?.note || ''
})

const editFolderOptions = computed(() =>
  editFolders.value
    .filter((f) => f.name.toUpperCase() !== 'INBOX')
    .map((f) => ({
      label: `${f.name}（已索引 ${f.indexed_count} / 服务端 ${f.num_messages}）`,
      value: f.name
    }))
)

const rebaselineFolderOptions = computed(() => {
  if (rebaselineFolders.value.length === 0) {
    return [{ label: 'INBOX', value: 'INBOX' }]
  }
  return rebaselineFolders.value.map((f) => ({
    label: `${f.name}（已索引 ${f.indexed_count} / 服务端 ${f.num_messages}）`,
    value: f.name
  }))
})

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
    connected: '已连接',
    polling: '轮询中',
    reconnecting: '重连中',
    auth_error: '认证失败',
    disabled: '已停用',
    starting: '启动中'
  }
  return m[s] || s
}

function formatTime(t: string): string {
  if (!t) return '待同步'
  const d = new Date(t)
  return Number.isNaN(d.getTime()) ? t : d.toLocaleString()
}

function applyPreset(id: string) {
  const p = presets.value.find((item) => item.id === id)
  if (!p) return
  if (p.imap_host) form.value.imap_host = p.imap_host
  form.value.imap_port = p.imap_port
  form.value.imap_tls = p.imap_tls
  if (p.smtp_host) form.value.smtp_host = p.smtp_host
  form.value.smtp_port = p.smtp_port
  form.value.smtp_tls = p.smtp_tls
  form.value.save_sent_copy = p.save_sent_copy
}

function onEmailBlur() {
  if (!form.value.email) return
  if (!form.value.username) form.value.username = form.value.email
  const domain = form.value.email.split('@')[1]?.toLowerCase()
  if (!domain) return
  const matched = presets.value.find((p) => p.domains?.includes(domain))
  if (matched && !editing.value) {
    form.value.preset = matched.id
    applyPreset(matched.id)
  }
}

async function loadAccountFolders(accountId: string, refresh: boolean) {
  if (!accountId) return
  loadingFolders.value = true
  try {
    const q = refresh ? '?refresh=1' : ''
    const res = await apiRequest<{ folders: FolderInfo[] }>(`/api/admin/accounts/${encodeURIComponent(accountId)}/folders${q}`)
    editFolders.value = res.folders || []
    if (refresh) message.success(`已刷新 ${editFolders.value.length} 个文件夹`)
  } catch (e) {
    if (refresh) message.error(e instanceof Error ? e.message : '刷新文件夹失败')
  } finally {
    loadingFolders.value = false
  }
}

function openCreate() {
  editing.value = false
  form.value = defaultForm()
  editFolders.value = []
  showModal.value = true
}

function openEdit(acc: Account) {
  editing.value = true
  form.value = {
    id: acc.id,
    email: acc.email,
    display_name: acc.display_name,
    preset: acc.preset || 'custom',
    imap_host: acc.imap_host,
    imap_port: acc.imap_port,
    imap_tls: acc.imap_tls,
    smtp_host: acc.smtp_host,
    smtp_port: acc.smtp_port,
    smtp_tls: acc.smtp_tls,
    username: acc.username,
    password: '',
    poll_folders: [...(acc.poll_folders || [])],
    save_sent_copy: acc.save_sent_copy,
    allow_send: acc.allow_send,
    allow_delete: acc.allow_delete,
    idle_refresh_sec: acc.idle_refresh_sec,
    poll_interval_sec: acc.poll_interval_sec,
    enabled: acc.enabled
  }
  editFolders.value = []
  showModal.value = true
  void loadAccountFolders(acc.id, false)
}

async function openRebaseline(acc: Account) {
  rebaselineTarget.value = acc
  rebaselineForm.value = { days: 0, folders: [] }
  rebaselineFolders.value = []
  showRebaselineModal.value = true
  try {
    const res = await apiRequest<{ folders: FolderInfo[] }>(`/api/admin/accounts/${encodeURIComponent(acc.id)}/folders`)
    rebaselineFolders.value = res.folders || []
  } catch {
    rebaselineFolders.value = []
  }
}

async function startRebaseline() {
  if (!rebaselineTarget.value) return
  rebaselining.value = true
  try {
    await apiRequest(`/api/admin/accounts/${encodeURIComponent(rebaselineTarget.value.id)}/rebaseline`, {
      method: 'POST',
      body: JSON.stringify(rebaselineForm.value)
    })
    message.success(`已启动 ${rebaselineTarget.value.email} 后台历史重扫`)
    showRebaselineModal.value = false
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '启动重扫失败')
  } finally {
    rebaselining.value = false
  }
}

function openTestSend(acc: Account) {
  testSendTarget.value = acc
  testSendTo.value = acc.email
  showTestSendModal.value = true
}

async function runTestSend() {
  if (!testSendTarget.value) return
  sendingTest.value = true
  try {
    const res = await apiRequest<{ ok: boolean; to?: string; error?: string }>(
      `/api/admin/accounts/${encodeURIComponent(testSendTarget.value.id)}/test-send`,
      { method: 'POST', body: JSON.stringify({ to: testSendTo.value }) }
    )
    if (res.ok) {
      message.success(`测试邮件已发送至 ${res.to || testSendTo.value}`)
      showTestSendModal.value = false
    } else {
      message.error(`发信失败：${res.error || '未知错误'}`)
    }
  } catch (e) {
    message.error(e instanceof Error ? e.message : '发信测试失败')
  } finally {
    sendingTest.value = false
  }
}

async function testDraft() {
  testingDraft.value = true
  try {
    const res = await apiRequest<{ ok: boolean; error?: string }>('/api/admin/accounts/test-draft', {
      method: 'POST',
      body: JSON.stringify(form.value)
    })
    if (res.ok) message.success('IMAP/SMTP 连接测试通过')
    else message.error('连接失败：' + (res.error || '未知错误'))
  } catch (e) {
    message.error(e instanceof Error ? e.message : '测试失败')
  } finally {
    testingDraft.value = false
  }
}

async function saveAccount() {
  saving.value = true
  try {
    const url = editing.value ? `/api/admin/accounts/${encodeURIComponent(form.value.id)}` : '/api/admin/accounts'
    const method = editing.value ? 'PUT' : 'POST'
    await apiRequest(url, { method, body: JSON.stringify(form.value) })
    message.success('账号已保存')
    showModal.value = false
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    saving.value = false
  }
}

async function toggleEnabled(acc: Account, val: boolean) {
  try {
    await apiRequest(`/api/admin/accounts/${encodeURIComponent(acc.id)}`, {
      method: 'PUT',
      body: JSON.stringify({
        id: acc.id,
        email: acc.email,
        display_name: acc.display_name,
        preset: acc.preset,
        imap_host: acc.imap_host,
        imap_port: acc.imap_port,
        imap_tls: acc.imap_tls,
        smtp_host: acc.smtp_host,
        smtp_port: acc.smtp_port,
        smtp_tls: acc.smtp_tls,
        username: acc.username,
        password: '',
        save_sent_copy: acc.save_sent_copy,
        allow_send: acc.allow_send,
        allow_delete: acc.allow_delete,
        poll_folders: acc.poll_folders || [],
        idle_refresh_sec: acc.idle_refresh_sec,
        poll_interval_sec: acc.poll_interval_sec,
        insecure_skip_verify: acc.insecure_skip_verify,
        enabled: val
      })
    })
    message.success(val ? `已启用 ${acc.email}` : `已停用 ${acc.email}`)
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '切换状态失败')
  }
}

async function triggerSync(acc: Account) {
  syncingId.value = acc.id
  try {
    await apiRequest(`/api/admin/accounts/${encodeURIComponent(acc.id)}/sync`, { method: 'POST' })
    message.success(`${acc.email} 增量同步已完成`)
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '同步失败')
  } finally {
    syncingId.value = ''
  }
}

async function testExisting(acc: Account) {
  testingId.value = acc.id
  try {
    const res = await apiRequest<{ ok: boolean; error?: string }>(`/api/admin/accounts/${encodeURIComponent(acc.id)}/test`, {
      method: 'POST'
    })
    if (res.ok) message.success(`${acc.email} 连接正常`)
    else message.error(`${acc.email} 连接失败：${res.error}`)
  } catch (e) {
    message.error(e instanceof Error ? e.message : '测试失败')
  } finally {
    testingId.value = ''
  }
}

async function removeAccount(acc: Account) {
  try {
    await apiRequest(`/api/admin/accounts/${encodeURIComponent(acc.id)}`, { method: 'DELETE' })
    message.success('已删除账号')
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '删除失败')
  }
}

const columns: DataTableColumns<Account> = [
  {
    title: '账号',
    key: 'email',
    minWidth: 200,
    render: (row) =>
      h('div', [
        h('div', { style: 'font-weight: 600' }, row.display_name || row.id),
        h('div', { class: 'mm-mono', style: 'color: #6b7280' }, `${row.email} · ${row.id}`)
      ])
  },
  {
    title: '状态与进度',
    key: 'status',
    width: 170,
    render: (row) => {
      const prog = progressMap.value[row.id]
      const tag = h(
        NTag,
        { size: 'small', type: statusTagType(row.status), bordered: false },
        { default: () => statusLabel(row.status) }
      )
      const items = [
        row.last_error
          ? h(
              NTooltip,
              null,
              {
                trigger: () => tag,
                default: () => row.last_error
              }
            )
          : tag
      ]
      if (prog && prog.running) {
        const text = prog.total > 0 ? `重扫中 ${prog.processed}/${prog.total}` : '重扫初始化中...'
        items.push(h('div', { style: 'font-size: 12px; color: #2563eb; margin-top: 4px' }, text))
      } else if (row.last_error) {
        items.push(
          h(
            'div',
            { style: 'font-size: 11px; color: #dc2626; margin-top: 4px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 155px' },
            row.last_error
          )
        )
      }
      return h('div', items)
    }
  },
  {
    title: '已索引 / 服务端',
    key: 'message_count',
    width: 145,
    render: (row) =>
      h(
        NButton,
        {
          size: 'small',
          secondary: true,
          onClick: () => router.push({ name: 'messages', query: { account_id: row.id } })
        },
        {
          default: () =>
            row.server_messages && row.server_messages > 0
              ? `${row.message_count ?? 0} / ${row.server_messages}`
              : `${row.message_count ?? 0} 封`
        }
      )
  },
  {
    title: '最近同步',
    key: 'last_sync_at',
    width: 160,
    render: (row) => h('span', { style: 'font-size: 12px; color: #4b5563' }, formatTime(row.last_sync_at))
  },
  {
    title: '启用',
    key: 'enabled',
    width: 72,
    render: (row) =>
      h(NSwitch, {
        size: 'small',
        value: row.enabled,
        onUpdateValue: (val: boolean) => toggleEnabled(row, val)
      })
  },
  {
    title: '操作',
    key: 'actions',
    width: 315,
    render: (row) => {
      const moreOpts = [
        { label: '重扫历史邮件', key: 'rebaseline', disabled: !row.enabled },
        { label: '测试连接（登录）', key: 'test' },
        { label: 'SMTP 发信实测', key: 'test-send' }
      ]
      return h(NSpace, { size: 6 }, {
        default: () => [
          h(
            NButton,
            {
              size: 'small',
              secondary: true,
              disabled: !row.enabled,
              loading: syncingId.value === row.id,
              onClick: () => triggerSync(row)
            },
            { default: () => '同步' }
          ),
          h(NButton, { size: 'small', secondary: true, onClick: () => openEdit(row) }, { default: () => '编辑' }),
          h(
            NDropdown,
            {
              trigger: 'click',
              options: moreOpts,
              onSelect: (key: string) => {
                if (key === 'rebaseline') void openRebaseline(row)
                if (key === 'test') void testExisting(row)
                if (key === 'test-send') openTestSend(row)
              }
            },
            {
              default: () =>
                h(
                  NButton,
                  { size: 'small', secondary: true, loading: testingId.value === row.id },
                  { default: () => '更多' }
                )
            }
          ),
          h(
            NPopconfirm,
            {
              positiveText: '确认删除',
              negativeText: '取消',
              onPositiveClick: () => removeAccount(row)
            },
            {
              trigger: () => h(NButton, { size: 'small', type: 'error', secondary: true }, { default: () => '删除' }),
              default: () => `确认删除账号 ${row.email} 及其本地邮件索引缓存？`
            }
          )
        ]
      })
    }
  }
]

async function load() {
  loading.value = true
  try {
    const [accRes, preRes] = await Promise.all([
      apiRequest<{ accounts: Account[]; sync_progress?: Record<string, SyncProgress> }>('/api/admin/accounts'),
      apiRequest<{ presets: Preset[] }>('/api/admin/presets')
    ])
    accounts.value = accRes.accounts || []
    progressMap.value = accRes.sync_progress || {}
    presets.value = preRes.presets || []
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void load()
  if (typeof EventSource !== 'undefined') {
    es = new EventSource('/api/admin/stream')
    es.addEventListener('account_status', () => {
      void load()
    })
    es.addEventListener('sync_progress', (ev: MessageEvent) => {
      try {
        const p = JSON.parse(ev.data) as SyncProgress
        progressMap.value = { ...progressMap.value, [p.account_id]: p }
        if (!p.running) {
          void load()
        }
      } catch {
        // ignore
      }
    })
  }
})

onUnmounted(() => {
  es?.close()
})
</script>
