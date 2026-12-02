<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">邮箱账号</h1>
        <p class="mm-page-subtitle">配置 QQ / 163 / 126 / iCloud / 阿里云或自定义 IMAP/SMTP 账号，授权码使用 AES-256-GCM 加密存储</p>
      </div>
      <n-space>
        <n-button secondary :loading="loading" @click="load">刷新</n-button>
        <n-button type="primary" @click="openCreate">添加邮箱账号</n-button>
      </n-space>
    </div>

    <n-card size="small">
      <n-data-table :columns="columns" :data="accounts" :loading="loading" :bordered="false" :scroll-x="820" />
    </n-card>

    <n-modal v-model:show="showModal" preset="card" :title="editing ? '编辑邮箱账号' : '添加邮箱账号'" style="width: 680px; max-width: 95vw">
      <n-form label-placement="left" label-width="120">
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
          <n-input v-model:value="pollFoldersText" placeholder="逗号分隔，如 Junk, Work（INBOX 默认 IDLE 实时监听）" />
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
  </div>
</template>

<script setup lang="ts">
import { computed, h, onMounted, ref } from 'vue'
import { NButton, NSpace, NTag, useMessage, type DataTableColumns } from 'naive-ui'
import { apiRequest, type Account, type Preset } from '../api'

const message = useMessage()
const loading = ref(false)
const saving = ref(false)
const testingDraft = ref(false)
const testingId = ref('')
const accounts = ref<Account[]>([])
const presets = ref<Preset[]>([])
const showModal = ref(false)
const editing = ref(false)
const pollFoldersText = ref('')

const tlsOptions = [
  { label: '隐式 TLS (SSL)', value: 'tls' },
  { label: 'STARTTLS', value: 'starttls' },
  { label: '明文 (仅本地测试)', value: 'plain' }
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

function openCreate() {
  editing.value = false
  form.value = defaultForm()
  pollFoldersText.value = ''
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
    save_sent_copy: acc.save_sent_copy,
    allow_send: acc.allow_send,
    allow_delete: acc.allow_delete,
    idle_refresh_sec: acc.idle_refresh_sec,
    poll_interval_sec: acc.poll_interval_sec,
    enabled: acc.enabled
  }
  pollFoldersText.value = (acc.poll_folders || []).join(', ')
  showModal.value = true
}

function buildPayload() {
  return {
    ...form.value,
    poll_folders: pollFoldersText.value
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
  }
}

async function testDraft() {
  testingDraft.value = true
  try {
    const res = await apiRequest<{ ok: boolean; error?: string }>('/api/admin/accounts/test-draft', {
      method: 'POST',
      body: JSON.stringify(buildPayload())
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
    await apiRequest(url, { method, body: JSON.stringify(buildPayload()) })
    message.success('账号已保存')
    showModal.value = false
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    saving.value = false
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
  { title: '账号 ID', key: 'id', width: 140 },
  { title: '邮箱', key: 'email', minWidth: 180, ellipsis: { tooltip: true } },
  {
    title: '状态',
    key: 'status',
    width: 130,
    render: (row) => {
      const t = row.status === 'idle' ? 'success' : row.status === 'auth_error' ? 'error' : row.status === 'reconnecting' ? 'warning' : 'default'
      return h(NTag, { size: 'small', type: t, bordered: false }, { default: () => row.status })
    }
  },
  {
    title: '权限开关',
    key: 'perms',
    width: 150,
    render: (row) =>
      h(NSpace, { size: 4 }, {
        default: () => [
          h(NTag, { size: 'small', type: row.allow_send ? 'info' : 'default', bordered: false }, { default: () => (row.allow_send ? '可发信' : '禁发信') }),
          h(NTag, { size: 'small', type: row.allow_delete ? 'warning' : 'default', bordered: false }, { default: () => (row.allow_delete ? '可删信' : '禁删信') })
        ]
      })
  },
  {
    title: '操作',
    key: 'actions',
    width: 240,
    render: (row) =>
      h(NSpace, { size: 8 }, {
        default: () => [
          h(
            NButton,
            {
              size: 'small',
              secondary: true,
              loading: testingId.value === row.id,
              disabled: testingId.value !== '' && testingId.value !== row.id,
              onClick: () => testExisting(row)
            },
            { default: () => '测试连接' }
          ),
          h(NButton, { size: 'small', secondary: true, onClick: () => openEdit(row) }, { default: () => '编辑' }),
          h(NButton, { size: 'small', type: 'error', secondary: true, onClick: () => removeAccount(row) }, { default: () => '删除' })
        ]
      })
  }
]

async function load() {
  loading.value = true
  try {
    const [accRes, preRes] = await Promise.all([
      apiRequest<{ accounts: Account[] }>('/api/admin/accounts'),
      apiRequest<{ presets: Preset[] }>('/api/admin/presets')
    ])
    accounts.value = accRes.accounts || []
    presets.value = preRes.presets || []
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>
