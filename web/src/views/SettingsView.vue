<template>
  <div class="mm-page">
    <div class="mm-page-header">
      <div>
        <h1 class="mm-page-title">系统设置</h1>
        <p class="mm-page-subtitle">调整本地全文索引窗口、同步周期与事件保留时间，或修改后台登录密码</p>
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
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useMessage } from 'naive-ui'
import { apiRequest } from '../api'

const message = useMessage()
const savingSettings = ref(false)
const savingPwd = ref(false)

const settings = ref({
  index_days: 90,
  idle_refresh_seconds: 540,
  inbox_poll_seconds: 60,
  poll_interval_seconds: 600,
  events_retention_days: 30
})

const pwdForm = ref({
  current_password: '',
  new_password: ''
})

async function load() {
  const res = await apiRequest<{ settings: typeof settings.value }>('/api/admin/settings')
  if (res.settings) settings.value = res.settings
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

onMounted(load)
</script>
