<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">Agent 与 Token</h1>
        <p class="mm-page-subtitle">为 gorkbot、muse 等每个 Agent 签发独立 Bearer Token，精确限定可见邮箱、可用工具、发信速率与收件人白名单</p>
      </div>
      <n-space>
        <n-button secondary :loading="loading" @click="load">刷新</n-button>
        <n-button type="primary" @click="openCreate">创建 Agent Token</n-button>
      </n-space>
    </div>

    <n-alert v-if="createdPlaintext" type="warning" title="请立即复制新签发的 Token（仅展示一次）" closable @close="createdPlaintext = ''">
      <div class="mm-mono" style="margin: 8px 0; padding: 8px 12px; background: #fff; border-radius: 6px; border: 1px solid #e5e7eb; word-break: break-all">
        {{ createdPlaintext }}
      </div>
      <n-button size="small" type="primary" @click="copyToken">复制 Token</n-button>
    </n-alert>

    <n-card size="small">
      <n-data-table :columns="columns" :data="tokens" :loading="loading" :bordered="false" :scroll-x="860" />
    </n-card>

    <n-modal v-model:show="showSnippetModal" preset="card" :title="`MCP 接入配置 - ${snippetTokenName}`" style="width: 640px; max-width: 95vw">
      <n-form label-placement="top">
        <n-form-item label="MCP 服务地址（可改为你的雷池反代公网 HTTPS 地址）">
          <n-input v-model:value="mcpEndpointURL" placeholder="https://mail.example.com/mcp" />
        </n-form-item>
        <n-form-item label="Streamable HTTP MCP 客户端配置 (JSON)">
          <div style="width: 100%">
            <pre class="mm-mono" style="margin: 0 0 8px; white-space: pre-wrap; word-break: break-all; background: #f8fafc; padding: 12px; border-radius: 8px; border: 1px solid #e5e7eb">{{ mcpConfigJSON }}</pre>
            <n-button size="small" type="primary" @click="copyText(mcpConfigJSON)">复制 JSON 配置</n-button>
          </div>
        </n-form-item>
        <n-form-item label="快速连通性探活命令 (curl)">
          <div style="width: 100%">
            <pre class="mm-mono" style="margin: 0 0 8px; white-space: pre-wrap; word-break: break-all; background: #f8fafc; padding: 12px; border-radius: 8px; border: 1px solid #e5e7eb">{{ mcpCurlCmd }}</pre>
            <n-button size="small" secondary @click="copyText(mcpCurlCmd)">复制 curl 命令</n-button>
          </div>
        </n-form-item>
      </n-form>
      <template #footer>
        <n-space justify="end">
          <n-button secondary @click="showSnippetModal = false">关闭</n-button>
        </n-space>
      </template>
    </n-modal>

    <n-modal v-model:show="showModal" preset="card" :title="editingId ? '编辑 Token 权限' : '创建 Agent Token'" style="width: 600px; max-width: 95vw">
      <n-form label-placement="left" label-width="125">
        <n-form-item label="Agent 名称">
          <n-input v-model:value="form.name" placeholder="例如：gorkbot / muse" />
        </n-form-item>
        <n-form-item label="可见邮箱范围">
          <n-select v-model:value="form.accounts" multiple :options="accountOptions" placeholder="选择 * 或具体账号" />
        </n-form-item>
        <n-form-item label="允许的工具权限">
          <n-checkbox-group v-model:value="form.tools">
            <n-space>
              <n-checkbox value="read">读取 (read)</n-checkbox>
              <n-checkbox value="manage">管理 (manage)</n-checkbox>
              <n-checkbox value="send">发信 (send)</n-checkbox>
              <n-checkbox value="delete">删信移入回收站 (delete)</n-checkbox>
              <n-checkbox value="delete_permanent">彻底删除 (delete_permanent)</n-checkbox>
            </n-space>
          </n-checkbox-group>
        </n-form-item>
        <n-form-item label="关联 Webhook">
          <n-select v-model:value="form.webhook_target_id" clearable :options="targetOptions" placeholder="可选，记录关联推送目标" />
        </n-form-item>
        <n-form-item label="发信速率上限">
          <n-input-number v-model:value="form.send_rate_per_hour" :min="1" :max="500" />
          <span style="margin-left: 8px; color: #6b7280; font-size: 13px">封 / 小时</span>
        </n-form-item>
        <n-form-item label="收件人白名单">
          <n-input v-model:value="allowlistText" placeholder="可选，逗号分隔，如 *@company.com, alice@qq.com" />
        </n-form-item>
        <n-form-item label="状态">
          <n-switch v-model:value="form.enabled" />
        </n-form-item>
      </n-form>
      <template #footer>
        <n-space justify="end">
          <n-button secondary @click="showModal = false">取消</n-button>
          <n-button type="primary" :loading="saving" @click="save">保存</n-button>
        </n-space>
      </template>
    </n-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, h, onMounted, ref } from 'vue'
import { NButton, NPopconfirm, NSpace, NTag, useMessage, type DataTableColumns } from 'naive-ui'
import { apiRequest, type Account, type TokenRecord, type WebhookTarget } from '../api'

const message = useMessage()
const loading = ref(false)
const saving = ref(false)
const tokens = ref<TokenRecord[]>([])
const accounts = ref<Account[]>([])
const targets = ref<WebhookTarget[]>([])
const showModal = ref(false)
const editingId = ref('')
const createdPlaintext = ref('')
const allowlistText = ref('')

const showSnippetModal = ref(false)
const snippetTokenName = ref('')
const snippetTokenValue = ref('')
const defaultMCPURL =
  typeof window !== 'undefined'
    ? `${window.location.protocol}//${window.location.hostname}:8080/mcp`
    : 'https://mail.example.com/mcp'
const mcpEndpointURL = ref(defaultMCPURL)

const mcpConfigJSON = computed(() =>
  JSON.stringify(
    {
      mcpServers: {
        mailmcp: {
          type: 'streamable-http',
          url: mcpEndpointURL.value.trim() || defaultMCPURL,
          headers: {
            Authorization: `Bearer ${snippetTokenValue.value || '<YOUR_MAILMCP_TOKEN>'}`
          }
        }
      }
    },
    null,
    2
  )
)

const mcpCurlCmd = computed(
  () =>
    `curl -sS -X POST "${mcpEndpointURL.value.trim() || defaultMCPURL}" \\\n  -H "Authorization: Bearer ${snippetTokenValue.value || '<YOUR_MAILMCP_TOKEN>'}" \\\n  -H "Content-Type: application/json" \\\n  -H "Accept: application/json, text/event-stream" \\\n  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"curl","version":"1.0"}}}'`
)

function openSnippet(row: TokenRecord) {
  snippetTokenName.value = row.name
  snippetTokenValue.value =
    createdPlaintext.value && createdPlaintext.value.startsWith(row.token_prefix)
      ? createdPlaintext.value
      : `${row.token_prefix}***<替换为完整Token>`
  showSnippetModal.value = true
}

async function copyText(text: string) {
  try {
    await navigator.clipboard.writeText(text)
    message.success('已复制到剪贴板')
  } catch {
    message.info('请手动选中并复制')
  }
}

const form = ref({
  name: '',
  accounts: ['*'] as string[],
  tools: ['read'] as string[],
  webhook_target_id: '',
  send_rate_per_hour: 20,
  enabled: true
})

const accountOptions = computed(() => [
  { label: '全部账号 (*)', value: '*' },
  ...accounts.value.map((a) => ({ label: `${a.id} (${a.email})`, value: a.id }))
])

const targetOptions = computed(() =>
  targets.value.map((t) => ({ label: `${t.name} (${t.kind})`, value: t.id }))
)

function openCreate() {
  editingId.value = ''
  form.value = { name: '', accounts: ['*'], tools: ['read'], webhook_target_id: '', send_rate_per_hour: 20, enabled: true }
  allowlistText.value = ''
  showModal.value = true
}

function openEdit(row: TokenRecord) {
  editingId.value = row.id
  form.value = {
    name: row.name,
    accounts: [...row.accounts],
    tools: [...row.tools],
    webhook_target_id: row.webhook_target_id || '',
    send_rate_per_hour: row.send_rate_per_hour,
    enabled: row.enabled
  }
  allowlistText.value = (row.recipient_allowlist || []).join(', ')
  showModal.value = true
}

async function copyToken() {
  try {
    await navigator.clipboard.writeText(createdPlaintext.value)
    message.success('已复制到剪贴板')
  } catch {
    message.info('请手动选中并复制')
  }
}

async function save() {
  saving.value = true
  try {
    const payload = {
      ...form.value,
      recipient_allowlist: allowlistText.value.split(',').map((s) => s.trim()).filter(Boolean)
    }
    if (editingId.value) {
      await apiRequest(`/api/admin/tokens/${encodeURIComponent(editingId.value)}`, {
        method: 'PUT',
        body: JSON.stringify(payload)
      })
      message.success('Token 权限已更新')
    } else {
      const res = await apiRequest<{ token_plaintext: string }>('/api/admin/tokens', {
        method: 'POST',
        body: JSON.stringify(payload)
      })
      createdPlaintext.value = res.token_plaintext
      message.success('Token 创建成功')
    }
    showModal.value = false
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    saving.value = false
  }
}

async function revoke(row: TokenRecord) {
  try {
    await apiRequest(`/api/admin/tokens/${encodeURIComponent(row.id)}`, { method: 'DELETE' })
    message.success('Token 已吊销')
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '吊销失败')
  }
}

const columns: DataTableColumns<TokenRecord> = [
  { title: 'Agent 名称', key: 'name' },
  { title: '前缀', key: 'token_prefix', width: 130 },
  {
    title: '可见账号',
    key: 'accounts',
    render: (row) => h(NSpace, { size: 4 }, { default: () => row.accounts.map((a) => h(NTag, { size: 'small', bordered: false }, { default: () => a })) })
  },
  {
    title: '工具权限',
    key: 'tools',
    render: (row) => h(NSpace, { size: 4 }, { default: () => row.tools.map((t) => h(NTag, { size: 'small', type: t === 'send' || t.startsWith('delete') ? 'warning' : 'info', bordered: false }, { default: () => t })) })
  },
  {
    title: '状态',
    key: 'enabled',
    width: 90,
    render: (row) => h(NTag, { size: 'small', type: row.enabled ? 'success' : 'default', bordered: false }, { default: () => (row.enabled ? '启用' : '停用') })
  },
  {
    title: '操作',
    key: 'actions',
    width: 245,
    render: (row) =>
      h(NSpace, { size: 6 }, {
        default: () => [
          h(NButton, { size: 'small', secondary: true, onClick: () => openSnippet(row) }, { default: () => 'MCP 接入' }),
          h(NButton, { size: 'small', secondary: true, onClick: () => openEdit(row) }, { default: () => '编辑' }),
          h(
            NPopconfirm,
            {
              positiveText: '确认吊销',
              negativeText: '取消',
              onPositiveClick: () => revoke(row)
            },
            {
              trigger: () => h(NButton, { size: 'small', type: 'error', secondary: true }, { default: () => '吊销' }),
              default: () => `确认吊销 Agent「${row.name}」的 Token？吊销后立即失效。`
            }
          )
        ]
      })
  }
]

async function load() {
  loading.value = true
  try {
    const [tRes, aRes, wRes] = await Promise.all([
      apiRequest<{ tokens: TokenRecord[] }>('/api/admin/tokens'),
      apiRequest<{ accounts: Account[] }>('/api/admin/accounts'),
      apiRequest<{ targets: WebhookTarget[] }>('/api/admin/targets')
    ])
    tokens.value = tRes.tokens || []
    accounts.value = aRes.accounts || []
    targets.value = wRes.targets || []
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>
