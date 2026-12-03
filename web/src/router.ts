import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from './stores/auth'
import LoginView from './views/LoginView.vue'
import OverviewView from './views/OverviewView.vue'
import MessagesView from './views/MessagesView.vue'
import AccountsView from './views/AccountsView.vue'
import TokensView from './views/TokensView.vue'
import TargetsView from './views/TargetsView.vue'
import RulesView from './views/RulesView.vue'
import EventsView from './views/EventsView.vue'
import AuditView from './views/AuditView.vue'
import LogsView from './views/LogsView.vue'
import SettingsView from './views/SettingsView.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/login', name: 'login', component: LoginView, meta: { public: true } },
    { path: '/', name: 'overview', component: OverviewView },
    { path: '/messages', name: 'messages', component: MessagesView },
    { path: '/accounts', name: 'accounts', component: AccountsView },
    { path: '/tokens', name: 'tokens', component: TokensView },
    { path: '/targets', name: 'targets', component: TargetsView },
    { path: '/rules', name: 'rules', component: RulesView },
    { path: '/events', name: 'events', component: EventsView },
    { path: '/audit', name: 'audit', component: AuditView },
    { path: '/logs', name: 'logs', component: LogsView },
    { path: '/settings', name: 'settings', component: SettingsView }
  ]
})

router.beforeEach(async (to) => {
  const auth = useAuthStore()
  if (!auth.checked) {
    await auth.checkMe()
  }
  if (!to.meta.public && !auth.authenticated) {
    return { name: 'login' }
  }
  if (to.name === 'login' && auth.authenticated) {
    return { name: 'overview' }
  }
  return true
})
