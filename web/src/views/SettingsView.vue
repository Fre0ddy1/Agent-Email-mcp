<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">系统设置</h1>
        <p class="mm-page-subtitle">调整本地全文索引窗口、同步周期与事件保留时间，维护 SQLite 存储或修改后台登录密码</p>
      </div>
    </div>

    <div class="mm-equal-grid" style="grid-template-columns: repeat(auto-fit, minmax(360px, 1fr))">
      <n-card title="同步与保留参数" size="small">
        <n-form label-placement="left" label-width="150">
          <n-form-item label="全文索引天数">
            <n-input-number v-model:value="settings.index_days" :min="7" :max="3650" style="width: 140px" />
            <span style="margin-left: 10px; color: #6b7280; font-size: 13px; white-space: nowrap">天（默认 90）</span>
          </n-form-item>
          <n-form-item label="IDLE 刷新间隔">
            <n-input-number v-model:value="settings.idle_refresh_seconds" :min="60" :max="1700" style="width: 140px" />
            <span style="margin-left: 10px; color: #6b7280; font-size: 13px; white-space: nowrap">秒（默认 540）</span>
          </n-form-item>
          <n-form-item label="无 IDLE 邮箱轮询间隔">
            <n-input-number v-model:value="settings.inbox_poll_seconds" :min="30" :max="600" style="width: 140px" />
            <span style="margin-left: 10px; color: #6b7280; font-size: 13px; white-space: nowrap">秒（默认 60，126/163 建议 30–60）</span>
          </n-form-item>
          <n-form-item label="其他文件夹轮询间隔">
            <n-input-number v-model:value="settings.poll_interval_seconds" :min="60" :max="3600" style="width: 140px" />
            <span style="margin-left: 10px; color: #6b7280; font-size: 13px; white-space: nowrap">秒（默认 600）</span>
          </n-form-item>
          <n-form-item label="事件/投递保留天数">
            <n-input-number v-model:value="settings.events_retention_days" :min="1" :max="365" style="width: 140px" />
            <span style="margin-left: 10px; color: #6b7280; font-size: 13px; white-space: nowrap">天（默认 30）</span>
          </n-form-item>
        </n-form>
        <template #footer>
          <n-space justify="end">
            <n-button type="primary" :loading="savingSettings" @click="saveSettings">保存设置</n-button>
          </n-space>
        </template>
      </n-card>

      <n-card title="修改管理员密码" size="small">
        <n-form label-placement="left" label-width="110">
          <n-form-item label="当前密码">
            <n-input v-model:value="pwdForm.current_password" type="password" show-password-on="click" placeholder="请输入当前密码" />
          </n-form-item>
          <n-form-item label="新密码">
            <n-input v-model:value="pwdForm.new_password" type="password" show-password-on="click" placeholder="至少 8 位" />
          </n-form-item>
        </n-form>
        <template #footer>
          <n-space justify="end">
            <n-button type="primary" :loading="savingPwd" @click="changePassword">更新密码</n-button>
          </n-space>
        </template>
      </n-card>

      <n-card title="数据库与存储维护" size="small">
        <n-descriptions bordered :column="2" size="small" label-placement="left">
          <n-descriptions-item label="SQLite 体积">{{ formatBytes(dbStats.db_bytes) }}</n-descriptions-item>
          <n-descriptions-item label="可回收空间">{{ formatBytes(dbStats.free_bytes) }}</n-descriptions-item>
          <n-descriptions-item label="索引邮件数">{{ dbStats.messages_count }}</n-descriptions-item>
          <n-descriptions-item label="事件 / 投递记录">{{ dbStats.events_count }} / {{ dbStats.deliveries_count }}</n-descriptions-item>
        </n-descriptions>
        <div style="font-size: 12px; color: #6b7280; margin-top: 12px">
          将按当前保留天数清理过期事件/投递及超期正文全文缓存，并执行 WAL Checkpoint 与 VACUUM 压缩数据库文件。
        </div>
        <template #footer>
          <n-space justify="end">
            <n-popconfirm placement="top-end" positive-text="确认清理" negative-text="取消" @positive-click="runCleanup">
              <template #trigger>
                <n-button secondary :loading="cleaning">立即清理与压缩 (VACUUM)</n-button>
              </template>
              确认立即清理过期事件并压缩 SQLite 数据库？
            </n-popconfirm>
          </n-space>
        </template>
      </n-card>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useMessage } from 'naive-ui'
import { apiRequest, type DBStats } from '../api'

const message = useMessage()
const savingSettings = ref(false)
const savingPwd = ref(false)
const cleaning = ref(false)

const settings = ref({
  index_days: 90,
  idle_refresh_seconds: 540,
  inbox_poll_seconds: 60,
  poll_interval_seconds: 600,
  events_retention_days: 30
})

const dbStats = ref<DBStats>({
  db_bytes: 0,
  free_bytes: 0,
  messages_count: 0,
  events_count: 0,
  deliveries_count: 0
})

const pwdForm = ref({
  current_password: '',
  new_password: ''
})

function formatBytes(n: number): string {
  if (!n || n <= 0) return '0 B'
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / (1024 * 1024)).toFixed(2)} MB`
}

async function load() {
  const res = await apiRequest<{ settings: typeof settings.value; db_stats?: DBStats }>('/api/admin/settings')
  if (res.settings) settings.value = res.settings
  if (res.db_stats) dbStats.value = res.db_stats
}

async function saveSettings() {
  savingSettings.value = true
  try {
    await apiRequest('/api/admin/settings', {
      method: 'PUT',
      body: JSON.stringify(settings.value)
    })
    message.success('系统设置已保存')
  } catch (e) {
    message.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    savingSettings.value = false
  }
}

async function changePassword() {
  savingPwd.value = true
  try {
    await apiRequest('/api/admin/password', {
      method: 'POST',
      body: JSON.stringify(pwdForm.value)
    })
    pwdForm.value = { current_password: '', new_password: '' }
    message.success('管理员密码已更新')
  } catch (e) {
    message.error(e instanceof Error ? e.message : '修改失败')
  } finally {
    savingPwd.value = false
  }
}

async function runCleanup() {
  cleaning.value = true
  try {
    const res = await apiRequest<{ ok: boolean; db_stats?: DBStats }>('/api/admin/maintenance/cleanup', { method: 'POST' })
    if (res.db_stats) dbStats.value = res.db_stats
    message.success('过期数据清理与数据库压缩已完成')
  } catch (e) {
    message.error(e instanceof Error ? e.message : '清理失败')
  } finally {
    cleaning.value = false
  }
}

onMounted(load)
</script>
