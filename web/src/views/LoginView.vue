<template>
  <div style="min-height: 100vh; display: flex; align-items: center; justify-content: center; padding: 24px">
    <n-card title="MailMCP 管理后台登录" style="width: 100%; max-width: 400px" :bordered="true">
      <template #header-extra>
        <n-tag type="info" size="small" :bordered="false">单管理员</n-tag>
      </template>
      <n-form @submit.prevent="onSubmit">
        <n-form-item label="管理员密码">
          <n-input
            v-model:value="password"
            type="password"
            show-password-on="click"
            placeholder="请输入管理员密码"
            autofocus
            @keyup.enter="onSubmit"
          />
        </n-form-item>
        <n-alert v-if="errorMsg" type="error" :show-icon="true" style="margin-bottom: 16px">
          {{ errorMsg }}
        </n-alert>
        <n-button type="primary" block :loading="loading" @click="onSubmit">
          登录后台
        </n-button>
      </n-form>
    </n-card>
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useRouter } from 'vue-router'
import { useAuthStore } from '../stores/auth'

const router = useRouter()
const auth = useAuthStore()

const password = ref('')
const loading = ref(false)
const errorMsg = ref('')

async function onSubmit() {
  if (!password.value) {
    errorMsg.value = '请输入密码'
    return
  }
  loading.value = true
  errorMsg.value = ''
  try {
    await auth.login(password.value)
    router.push({ name: 'overview' })
  } catch (e) {
    errorMsg.value = e instanceof Error ? e.message : '登录失败'
  } finally {
    loading.value = false
  }
}
</script>
