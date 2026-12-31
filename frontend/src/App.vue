<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watchEffect } from 'vue'
import { language } from './i18n/core.ts'
import { commonText as t } from './i18n/messages/common.ts'
import { syncColumnPreference } from './features/requests/columnPreferences.ts'
import { refreshLocalZone, selectedZoneName, syncTimeZone } from './i18n/time.ts'
import DisplayPreferences from './components/DisplayPreferences.vue'
import ModalDialog from './components/ModalDialog.vue'
import { api, configureAuth, jsonBody, refreshSession, resetSession } from './api'
import { forgetRecords } from './editor'
import { forgetSecrets } from './secrets'
import type { PageKey, SessionResponse, SessionUser, SettingsSection } from './types'
import LoginPage from './pages/LoginPage.vue'
import DashboardPage from './pages/DashboardPage.vue'
import ProvidersPage from './pages/ProvidersPage.vue'
import RoutesPage from './pages/RoutesPage.vue'
import GroupsPage from './pages/GroupsPage.vue'
import KeysPage from './pages/KeysPage.vue'
import ProbePage from './pages/ProbePage.vue'
import PlaygroundPage from './pages/PlaygroundPage.vue'
import RequestsPage from './pages/RequestsPage.vue'
import UsagePage from './pages/UsagePage.vue'
import SettingsPage from './pages/SettingsPage.vue'
import NoticeBanner from './components/NoticeBanner.vue'
import ErrorBoundary from './components/ErrorBoundary.vue'
import GatewayStatus from './components/GatewayStatus.vue'
import NavIcon from './components/NavIcon.vue'
import OneTimeSecret from './components/OneTimeSecret.vue'

const navGroups = computed<Array<{ label: string; items: Array<{ key: PageKey; label: string }> }>>(() => [
  { label: t('overview'), items: [{ key: 'dashboard', label: 'Dashboard' }] },
  {
    label: 'Gateway',
    items: [
      { key: 'providers', label: 'Providers' },
      { key: 'routes', label: 'Routes / Models' },
      { key: 'groups', label: 'Model Groups' },
      { key: 'keys', label: 'API Keys' },
    ],
  },
  {
    label: t('toolbox'),
    items: [
      { key: 'probe', label: t('probe') },
      { key: 'playground', label: 'Playground' },
    ],
  },
  {
    label: 'Records',
    items: [
      { key: 'requests', label: t('requests') },
      { key: 'usage', label: t('usage') },
    ],
  },
  { label: t('system'), items: [{ key: 'settings', label: t('settings') }] },
])

const displayOpen = ref(false)
watchEffect(() => {
  if (typeof document === 'undefined') return
  document.documentElement.lang = language.value
  document.title = t('title')
  document.querySelector('meta[name="description"]')?.setAttribute('content', t('title'))
})

const pageComponents = {
  dashboard: DashboardPage,
  providers: ProvidersPage,
  routes: RoutesPage,
  groups: GroupsPage,
  keys: KeysPage,
  probe: ProbePage,
  playground: PlaygroundPage,
  requests: RequestsPage,
  usage: UsagePage,
  settings: SettingsPage,
}

const booting = ref(true)
const user = ref<SessionUser | null>(null)
const page = ref<PageKey>('dashboard')
const mobileOpen = ref(false)
const loggingOut = ref(false)
const updatedUsername = ref('')
const settingsSection = ref<SettingsSection>('gateway')

const pageLabel = computed(() => navGroups.value.flatMap((group) => group.items).find((item) => item.key === page.value)?.label ?? '')
const activeComponent = computed(() => pageComponents[page.value])
const activePageProps = computed(() => page.value === 'settings' ? {
  username: user.value?.username,
  section: settingsSection.value,
  onSelectSection: (section: SettingsSection) => { settingsSection.value = section },
  onCredentialsChanged: credentialsChanged,
} : {})

function readHash() {
  // Close global preferences before a cached page restores its own dialogs.
  displayOpen.value = false
  const candidate = window.location.hash.replace(/^#\/?/, '').split('?')[0] as PageKey
  if (Object.hasOwn(pageComponents, candidate)) page.value = candidate
  else window.location.hash = '#/dashboard'
  if (page.value !== 'settings') settingsSection.value = 'gateway'
  mobileOpen.value = false
}

function navigate(target: PageKey) {
  window.location.hash = `#/${target}`
}

function openAccountSettings() {
  settingsSection.value = 'account'
  navigate('settings')
}

function credentialsChanged(username: string) {
  updatedUsername.value = username
  unauthenticated()
}

function unauthenticated() {
  user.value = null
  displayOpen.value = false
  loggingOut.value = false
  forgetRecords()
  forgetSecrets()
  resetSession()
}

function authenticated(session: SessionResponse) {
  if (!session.authenticated || !session.user?.username) {
    unauthenticated()
    return
  }
  user.value = session.user
  updatedUsername.value = ''
  resetSession(session.csrf_token)
}

async function logout() {
  const signingOut = user.value
  loggingOut.value = true
  try {
    await api('/auth/logout', { method: 'POST', body: jsonBody({}) })
  } catch (reason) {
    // Another request may have already expired this login.
    if (user.value === signingOut) throw reason
  } finally {
    if (user.value === signingOut) unauthenticated()
  }
}

async function bootstrap() {
  configureAuth(unauthenticated)
  readHash()
  try {
    const session = await refreshSession()
    if (session.authenticated) authenticated(session)
  } catch {
    unauthenticated()
  } finally {
    booting.value = false
  }
}

onMounted(() => {
  window.addEventListener('hashchange', readHash)
  window.addEventListener('storage', syncColumnPreference)
  window.addEventListener('storage', syncTimeZone)
  window.addEventListener('focus', refreshLocalZone)
  void bootstrap()
})

onBeforeUnmount(() => {
  window.removeEventListener('hashchange', readHash)
  window.removeEventListener('storage', syncColumnPreference)
  window.removeEventListener('storage', syncTimeZone)
  window.removeEventListener('focus', refreshLocalZone)
})
</script>

<template>
  <div v-if="booting" class="boot-screen">
    <img class="boot-mark" src="../../assets/brand/mark.svg?inline" alt="FeatherGate" width="56" height="56" />
    <p>{{ t('boot') }}</p>
  </div>

  <LoginPage v-else-if="!user" :updated-username="updatedUsername" @authenticated="authenticated" />

  <div v-else class="app-shell">
    <button v-if="mobileOpen" class="drawer-backdrop" :aria-label="t('closeNav')" @click="mobileOpen = false" />
    <aside class="sidebar" :class="{ 'sidebar--open': mobileOpen }">
      <div class="brand">
        <img src="../../assets/brand/feathergate.svg?inline" alt="FeatherGate" width="166" height="33" />
      </div>

      <nav :aria-label="t('navigation')">
        <section v-for="group in navGroups" :key="group.items[0].key" class="nav-group">
          <p>{{ group.label }}</p>
          <button
            v-for="item in group.items"
            :key="item.key"
            type="button"
            :class="{ active: page === item.key }"
            @click="navigate(item.key)"
          >
            <span aria-hidden="true"><NavIcon :name="item.key" /></span>{{ item.label }}
          </button>
        </section>
      </nav>

      <GatewayStatus />
    </aside>

    <div class="app-main">
      <header class="topbar">
        <button class="menu-button" type="button" :aria-label="t('openNav')" @click="mobileOpen = true">☰</button>
        <div><span>{{ t('console') }}</span><strong>{{ pageLabel }}</strong></div>
        <div class="topbar__account">
          <button class="display-trigger" type="button" :aria-label="t('display')" :title="t('display') + ' · ' + selectedZoneName" aria-haspopup="dialog" @click="displayOpen = true">
            <svg aria-hidden="true" viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.7"><circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c5 5 5 13 0 18M12 3c-5 5-5 13 0 18"/></svg>
            <span class="display-language">{{ language === 'en' ? 'EN' : '中文' }}</span>
            <span class="display-city" data-current-zone>{{ selectedZoneName }}</span>
          </button>
          <div class="account-badge">{{ user.username.slice(0, 2).toUpperCase() }}</div>
          <span><strong :title="user.username">{{ user.username }}</strong><small>{{ t('admin') }}</small></span>
          <button class="button button--quiet button--small" type="button" :disabled="loggingOut" @click="logout">{{ t('signOut') }}</button>
        </div>
      </header>

      <main class="content">
        <NoticeBanner v-if="user.must_change_password" tone="warning" :title="t('change')">
          {{ t('temporary') }}
          <button class="text-button" type="button" @click="openAccountSettings">{{ t('account') }}</button>
        </NoticeBanner>
        <ErrorBoundary :reset-key="page">
          <KeepAlive :include="['PlaygroundPage', 'ProbePage']">
            <component :is="activeComponent" :key="page" v-bind="activePageProps" />
          </KeepAlive>
        </ErrorBoundary>
        <ModalDialog v-if="displayOpen" :title="t('display')" @close="displayOpen = false">
          <DisplayPreferences />
          <template #footer><button class="button button--primary" type="button" @click="displayOpen = false">{{ t('done') }}</button></template>
        </ModalDialog>
        <OneTimeSecret />
      </main>
    </div>
  </div>
</template>
