<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">路由与过滤规则</h1>
        <p class="mm-page-subtitle">按顺序匹配新邮件，路由至不同 Agent Webhook、打标签或丢弃广告；保存后立即生效</p>
      </div>
      <n-space>
        <n-button secondary :loading="loading" @click="load">刷新</n-button>
        <n-button type="primary" :loading="saving" @click="saveCurrentMode">保存规则</n-button>
      </n-space>
    </div>

    <n-card size="small">
      <n-tabs v-model:value="mode" type="line" animated>
        <n-tab-pane name="form" tab="表单模式">
          <n-space style="margin-bottom: 12px">
            <n-button type="primary" size="small" @click="addRule">新增规则</n-button>
          </n-space>
          <n-empty v-if="rulesList.length === 0" description="暂无规则，点击新增规则开始配置" />
          <div v-else style="display: flex; flex-direction: column; gap: 12px">
            <n-card v-for="(rule, idx) in rulesList" :key="rule.id || idx" size="small" embedded>
              <template #header>
                <n-space align="center">
                  <n-tag size="small" type="info" :bordered="false">#{{ idx + 1 }}</n-tag>
                  <n-input v-model:value="rule.name" size="small" placeholder="规则名称" style="width: 200px" />
                  <n-switch v-model:value="rule.enabled" size="small" />
                </n-space>
              </template>
              <template #header-extra>
                <n-space size="small">
                  <n-button size="small" secondary :disabled="idx === 0" @click="moveRule(idx, -1)">上移</n-button>
                  <n-button size="small" secondary :disabled="idx === rulesList.length - 1" @click="moveRule(idx, 1)">下移</n-button>
                  <n-button size="small" type="error" secondary @click="removeRule(idx)">删除</n-button>
                </n-space>
              </template>
              <n-grid :cols="3" :x-gap="12" :y-gap="8">
                <n-gi>
                  <n-form-item label="匹配账号 (逗号分隔)" label-placement="top" :show-feedback="false">
                    <n-input :value="(rule.match.accounts || []).join(', ')" placeholder="留空表示全部" @update:value="(v: string) => (rule.match.accounts = splitCSV(v))" />
                  </n-form-item>
                </n-gi>
                <n-gi>
                  <n-form-item label="发件人通配符" label-placement="top" :show-feedback="false">
                    <n-input :value="(rule.match.from || []).join(', ')" placeholder="如 *@invoice.*" @update:value="(v: string) => (rule.match.from = splitCSV(v))" />
                  </n-form-item>
                </n-gi>
                <n-gi>
                  <n-form-item label="主题关键词" label-placement="top" :show-feedback="false">
                    <n-input :value="(rule.match.subject_any || []).join(', ')" placeholder="如 发票, invoice" @update:value="(v: string) => (rule.match.subject_any = splitCSV(v))" />
                  </n-form-item>
                </n-gi>
                <n-gi>
                  <n-form-item label="发件人正则 (from_regex)" label-placement="top" :show-feedback="false">
                    <n-input v-model:value="rule.match.from_regex" placeholder="(newsletter|promo)@" />
                  </n-form-item>
                </n-gi>
                <n-gi>
                  <n-form-item label="路由目标 Webhook" label-placement="top" :show-feedback="false">
                    <n-select v-model:value="rule.actions.route" multiple :options="targetOptions" placeholder="选择推送目标" />
                  </n-form-item>
                </n-gi>
                <n-gi>
                  <n-form-item label="附加标签与控制" label-placement="top" :show-feedback="false">
                    <n-space align="center">
                      <n-input :value="(rule.actions.tag || []).join(', ')" size="small" style="width: 120px" placeholder="标签" @update:value="(v: string) => (rule.actions.tag = splitCSV(v))" />
                      <n-checkbox v-model:checked="rule.actions.drop">丢弃</n-checkbox>
                      <n-checkbox v-model:checked="rule.actions.stop">命中即停</n-checkbox>
                    </n-space>
                  </n-form-item>
                </n-gi>
              </n-grid>
            </n-card>
          </div>
        </n-tab-pane>

        <n-tab-pane name="yaml" tab="YAML 模式">
          <n-input
            v-model:value="yamlText"
            type="textarea"
            :rows="14"
            class="mm-mono"
            placeholder="- name: 默认路由&#10;  match: {}&#10;  actions:&#10;    route: [gorkbot-hook]"
          />
        </n-tab-pane>
      </n-tabs>
    </n-card>

    <n-card title="样例邮件规则测试" size="small">
      <n-grid :cols="4" :x-gap="12" :y-gap="8">
        <n-gi>
          <n-form-item label="账号 ID" label-placement="top" :show-feedback="false">
            <n-input v-model:value="sample.account_id" placeholder="qq-demo" />
          </n-form-item>
        </n-gi>
        <n-gi>
          <n-form-item label="发件人地址" label-placement="top" :show-feedback="false">
            <n-input v-model:value="sample.from_address" placeholder="billing@invoice.example.com" />
          </n-form-item>
        </n-gi>
        <n-gi>
          <n-form-item label="邮件主题" label-placement="top" :show-feedback="false">
            <n-input v-model:value="sample.subject" placeholder="2026年12月电子发票" />
          </n-form-item>
        </n-gi>
        <n-gi>
          <n-form-item label="文件夹与附件" label-placement="top" :show-feedback="false">
            <n-space align="center">
              <n-input v-model:value="sample.folder" style="width: 110px" />
              <n-checkbox v-model:checked="sample.has_attachment">含附件</n-checkbox>
              <n-button type="primary" size="small" :loading="testing" @click="testSample">测试命中</n-button>
            </n-space>
          </n-form-item>
        </n-gi>
      </n-grid>
      <n-alert v-if="testResult" :type="testResult.dropped ? 'warning' : 'success'" style="margin-top: 12px">
        命中规则：{{ (testResult.matched_rules || []).join(' → ') || '无' }} ｜
        路由目标：{{ (testResult.targets || []).join(', ') || '无' }} ｜
        标签：{{ (testResult.tags || []).join(', ') || '无' }} ｜
        是否丢弃：{{ testResult.dropped ? '是' : '否' }}
      </n-alert>
    </n-card>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useMessage } from 'naive-ui'
import { apiRequest, type Rule, type WebhookTarget } from '../api'

const message = useMessage()
const loading = ref(false)
const saving = ref(false)
const testing = ref(false)
const mode = ref<'form' | 'yaml'>('form')
const rulesList = ref<Rule[]>([])
const yamlText = ref('')
const targets = ref<WebhookTarget[]>([])

const sample = ref({
  account_id: 'qq-demo',
  email: 'demo@qq.com',
  folder: 'INBOX',
  from_name: '财务中心',
  from_address: 'billing@invoice.example.com',
  subject: '2026年12月电子发票',
  snippet: '请查收附件发票',
  has_attachment: true
})

const testResult = ref<{
  matched_rules: string[]
  targets: string[]
  tags: string[]
  dropped: boolean
} | null>(null)

const targetOptions = computed(() =>
  targets.value.map((t) => ({ label: `${t.name} (${t.id})`, value: t.id }))
)

function splitCSV(v: string): string[] {
  return v.split(',').map((s) => s.trim()).filter(Boolean)
}

function addRule() {
  rulesList.value.push({
    id: `rule_${Date.now()}`,
    name: `新规则 ${rulesList.value.length + 1}`,
    priority: (rulesList.value.length + 1) * 10,
    enabled: true,
    match: {},
    actions: { route: [] }
  })
}

function removeRule(idx: number) {
  rulesList.value.splice(idx, 1)
}

function moveRule(idx: number, delta: number) {
  const next = idx + delta
  if (next < 0 || next >= rulesList.value.length) return
  const item = rulesList.value[idx]
  rulesList.value.splice(idx, 1)
  rulesList.value.splice(next, 0, item)
  rulesList.value.forEach((r, i) => {
    r.priority = (i + 1) * 10
  })
}

async function saveCurrentMode() {
  saving.value = true
  try {
    const body =
      mode.value === 'yaml'
        ? { yaml: yamlText.value }
        : { rules: rulesList.value.map((r, i) => ({ ...r, priority: (i + 1) * 10 })) }
    const res = await apiRequest<{ rules: Rule[]; yaml: string }>('/api/admin/rules', {
      method: 'PUT',
      body: JSON.stringify(body)
    })
    rulesList.value = res.rules || []
    yamlText.value = res.yaml || ''
    message.success('规则已保存并即时生效')
  } catch (e) {
    message.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    saving.value = false
  }
}

async function testSample() {
  testing.value = true
  try {
    const body =
      mode.value === 'yaml'
        ? { yaml: yamlText.value, sample: sample.value }
        : { rules: rulesList.value, sample: sample.value }
    const res = await apiRequest<{ result: NonNullable<typeof testResult.value> }>('/api/admin/rules/test', {
      method: 'POST',
      body: JSON.stringify(body)
    })
    testResult.value = res.result
  } catch (e) {
    message.error(e instanceof Error ? e.message : '测试失败')
  } finally {
    testing.value = false
  }
}

async function load() {
  loading.value = true
  try {
    const [rRes, tRes] = await Promise.all([
      apiRequest<{ rules: Rule[]; yaml: string }>('/api/admin/rules'),
      apiRequest<{ targets: WebhookTarget[] }>('/api/admin/targets')
    ])
    rulesList.value = rRes.rules || []
    yamlText.value = rRes.yaml || ''
    targets.value = tRes.targets || []
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>
