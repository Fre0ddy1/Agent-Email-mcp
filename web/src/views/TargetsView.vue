<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">Webhook 目标</h1>
        <p class="mm-page-subtitle">配置新邮件推送目标，支持通用 HMAC 签名 JSON、OpenClaw /hooks/agent 及自定义 Go 模板</p>
      </div>
      <n-space>
        <n-button secondary :loading="loading" @click="load">刷新</n-button>
        <n-button type="primary" @click="openCreate">新增 Webhook 目标</n-button>
      </n-space>
    </div>

    <n-card size="small">
      <n-data-table :columns="columns" :data="targets" :loading="loading" :bordered="false" :scroll-x="860" />
    </n-card>

    <n-modal v-model:show="showModal" preset="card" :title="editing ? '编辑 Webhook 目标' : '新增 Webhook 目标'" style="width: 640px; max-width: 95vw">
      <n-form label-placement="left" label-width="120">
        <n-form-item label="目标 ID">
          <n-input v-model:value="form.id" :disabled="editing" placeholder="如 gorkbot-hook（留空自动生成）" />
        </n-form-item>
        <n-form-item label="名称">
          <n-input v-model:value="form.name" placeholder="如 GrokBot Webhook" />
        </n-form-item>
        <n-form-item label="模板类型">
          <n-select v-model:value="form.kind" :options="kindOptions" />
        </n-form-item>
        <n-form-item label="目标 URL">
          <n-input v-model:value="form.url" placeholder="https://agent.example.com/hooks/mail" />
        </n-form-item>
        <n-form-item :label="form.kind === 'openclaw' ? 'Bearer Token' : 'HMAC Secret'">
          <n-input
            v-model:value="form.secret"
            type="password"
            show-password-on="click"
            :placeholder="editing ? '留空表示保持原有密钥' : '用于签名或 Bearer 鉴权'"
          />
        </n-form-item>

        <template v-if="form.kind === 'openclaw'">
          <n-form-item label="Agent ID">
            <n-input v-model:value="openclawCfg.agent_id" placeholder="main" />
          </n-form-item>
          <n-form-item label="同步投递到聊天">
            <n-switch v-model:value="openclawCfg.deliver" />
          </n-form-item>
        </template>

        <template v-if="form.kind === 'custom'">
          <n-form-item label="HTTP Method">
            <n-input v-model:value="customCfg.method" placeholder="POST" />
          </n-form-item>
          <n-form-item label="Body 模板">
            <n-input
              v-model:value="customCfg.body_template"
              type="textarea"
              :rows="5"
              placeholder="{&quot;event_id&quot;:{{json .EventID}},&quot;subject&quot;:{{json .Message.Subject}}}"
            />
          </n-form-item>
        </template>

        <n-form-item label="启用状态">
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
import { h, onMounted, ref } from 'vue'
import { NButton, NPopconfirm, NSpace, NTag, useMessage, type DataTableColumns } from 'naive-ui'
import { apiRequest, type WebhookTarget } from '../api'

const message = useMessage()
const loading = ref(false)
const saving = ref(false)
const targets = ref<WebhookTarget[]>([])
const showModal = ref(false)
const editing = ref(false)

const kindOptions = [
  { label: '通用 JSON (HMAC 签名)', value: 'generic' },
  { label: 'OpenClaw (/hooks/agent)', value: 'openclaw' },
  { label: '自定义 Go 模板', value: 'custom' }
]

const form = ref({
  id: '',
  name: '',
  kind: 'generic' as 'generic' | 'openclaw' | 'custom',
  url: '',
  secret: '',
  enabled: true
})
const openclawCfg = ref({ agent_id: 'main', deliver: false })
const customCfg = ref({ method: 'POST', url_template: '', headers_template: {} as Record<string, string>, body_template: '' })

function openCreate() {
  editing.value = false
  form.value = { id: '', name: '', kind: 'generic', url: '', secret: '', enabled: true }
  openclawCfg.value = { agent_id: 'main', deliver: false }
  customCfg.value = { method: 'POST', url_template: '', headers_template: {}, body_template: '{"event_id":{{json .EventID}},"subject":{{json .Message.Subject}}}' }
  showModal.value = true
}

function openEdit(row: WebhookTarget) {
  editing.value = true
  form.value = { id: row.id, name: row.name, kind: row.kind, url: row.url, secret: '', enabled: row.enabled }
  try {
    const parsed = JSON.parse(row.config_json || '{}')
    if (row.kind === 'openclaw') {
      openclawCfg.value = { agent_id: parsed.agent_id || 'main', deliver: Boolean(parsed.deliver) }
    } else if (row.kind === 'custom') {
      customCfg.value = {
        method: parsed.method || 'POST',
        url_template: parsed.url_template || '',
        headers_template: parsed.headers_template || {},
        body_template: parsed.body_template || ''
      }
    }
  } catch {
    // ignore malformed json
  }
  showModal.value = true
}

async function save() {
  saving.value = true
  try {
    let configJSON = '{}'
    if (form.value.kind === 'openclaw') configJSON = JSON.stringify(openclawCfg.value)
    if (form.value.kind === 'custom') configJSON = JSON.stringify(customCfg.value)

    const url = editing.value ? `/api/admin/targets/${encodeURIComponent(form.value.id)}` : '/api/admin/targets'
    await apiRequest(url, {
      method: editing.value ? 'PUT' : 'POST',
      body: JSON.stringify({ ...form.value, config_json: configJSON })
    })
    message.success('Webhook 目标已保存')
    showModal.value = false
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    saving.value = false
  }
}

async function testSend(row: WebhookTarget) {
  try {
    const res = await apiRequest<{ ok: boolean; status_code: number; response_snippet: string; error?: string }>(
      `/api/admin/targets/${encodeURIComponent(row.id)}/test`,
      { method: 'POST' }
    )
    if (res.ok) message.success(`测试推送成功 (HTTP ${res.status_code})`)
    else message.error(`测试失败：${res.error || `HTTP ${res.status_code}`} ${res.response_snippet || ''}`)
  } catch (e) {
    message.error(e instanceof Error ? e.message : '测试失败')
  }
}

async function remove(row: WebhookTarget) {
  try {
    await apiRequest(`/api/admin/targets/${encodeURIComponent(row.id)}`, { method: 'DELETE' })
    message.success('已删除目标')
    await load()
  } catch (e) {
    message.error(e instanceof Error ? e.message : '删除失败')
  }
}

const columns: DataTableColumns<WebhookTarget> = [
  { title: '目标 ID', key: 'id', width: 150 },
  { title: '名称', key: 'name', width: 160 },
  {
    title: '类型',
    key: 'kind',
    width: 110,
    render: (row) => h(NTag, { size: 'small', type: 'info', bordered: false }, { default: () => row.kind })
  },
  { title: 'URL', key: 'url', ellipsis: { tooltip: true } },
  {
    title: '状态',
    key: 'enabled',
    width: 80,
    render: (row) => h(NTag, { size: 'small', type: row.enabled ? 'success' : 'default', bordered: false }, { default: () => (row.enabled ? '启用' : '停用') })
  },
  {
    title: '操作',
    key: 'actions',
    width: 240,
    render: (row) =>
      h(NSpace, { size: 8 }, {
        default: () => [
          h(NButton, { size: 'small', secondary: true, onClick: () => testSend(row) }, { default: () => '测试发送' }),
          h(NButton, { size: 'small', secondary: true, onClick: () => openEdit(row) }, { default: () => '编辑' }),
          h(
            NPopconfirm,
            {
              positiveText: '确认删除',
              negativeText: '取消',
              onPositiveClick: () => remove(row)
            },
            {
              trigger: () => h(NButton, { size: 'small', type: 'error', secondary: true }, { default: () => '删除' }),
              default: () => `确认删除 Webhook 目标「${row.name}」？`
            }
          )
        ]
      })
  }
]

async function load() {
  loading.value = true
  try {
    const res = await apiRequest<{ targets: WebhookTarget[] }>('/api/admin/targets')
    targets.value = res.targets || []
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>
