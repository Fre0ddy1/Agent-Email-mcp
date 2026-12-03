<template>
  <n-config-provider :theme-overrides="themeOverrides" :locale="zhCN" :date-locale="dateZhCN">
    <n-message-provider>
      <n-dialog-provider>
        <div v-if="route.meta.public" style="min-height: 100vh">
          <router-view />
        </div>
        <n-layout v-else has-sider style="min-height: 100vh">
          <n-layout-sider
            bordered
            :width="236"
            content-style="padding: 16px 10px; display: flex; flex-direction: column; height: 100%;"
          >
            <div style="padding: 4px 12px 16px">
              <div style="display: flex; align-items: center; gap: 8px">
                <span style="font-size: 18px; font-weight: 700; letter-spacing: -0.3px">MailMCP</span>
                <n-tag v-if="auth.demoMode" type="warning" size="small" :bordered="false">DEMO</n-tag>
              </div>
              <div style="font-size: 12px; color: #6b7280; margin-top: 2px; white-space: nowrap">NAS 邮件聚合与实时推送</div>
            </div>
            <n-menu
              :value="String(route.name || 'overview')"
              :options="menuOptions"
              @update:value="onMenuSelect"
            />
            <div style="margin-top: auto; padding: 12px 8px 0">
              <n-button block secondary @click="onLogout">退出登录</n-button>
            </div>
          </n-layout-sider>
          <n-layout>
            <n-layout-content content-style="padding: 20px 24px; max-width: 1360px;">
              <router-view />
            </n-layout-content>
          </n-layout>
        </n-layout>
      </n-dialog-provider>
    </n-message-provider>
  </n-config-provider>
</template>

<script setup lang="ts">
import { dateZhCN, zhCN, type GlobalThemeOverrides, type MenuOption } from 'naive-ui'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from './stores/auth'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()

const themeOverrides: GlobalThemeOverrides = {
  common: {
    primaryColor: '#2563eb',
    primaryColorHover: '#1d4ed8',
    primaryColorPressed: '#1e40af',
    borderRadius: '8px'
  }
}

const menuOptions: MenuOption[] = [
  { label: '概览', key: 'overview' },
  { label: '邮件索引', key: 'messages' },
  { label: '邮箱账号', key: 'accounts' },
  { label: 'Agent 与 Token', key: 'tokens' },
  { label: 'Webhook 目标', key: 'targets' },
  { label: '路由规则', key: 'rules' },
  { label: '事件与投递', key: 'events' },
  { label: '审计日志', key: 'audit' },
  { label: '运行日志', key: 'logs' },
  { label: '系统设置', key: 'settings' }
]

function onMenuSelect(key: string) {
  router.push({ name: key })
}

async function onLogout() {
  await auth.logout()
  router.push({ name: 'login' })
}
</script>
