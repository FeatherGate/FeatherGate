<script setup lang="ts">
import { noticeText } from '../i18n/notice.ts'
import { settingsText as t } from '../i18n/messages/settings.ts'
import { columnPickerText } from '../i18n/messages/columnPicker.ts'
import ColumnPicker from '../features/requests/ColumnPicker.vue'
import SettingHelp from '../components/SettingHelp.vue'
import DisplayPreferences from '../components/DisplayPreferences.vue'
import { computed, onMounted, watch } from 'vue'
import PageErrors from '../components/PageErrors.vue'
import { commonText } from '../i18n/messages/common.ts'
import SettingsIcon from '../features/settings/SettingsIcon.vue'
import AccountSection from '../features/settings/AccountSection.vue'
import ConfigSection from '../features/settings/ConfigSection.vue'
import GatewaySection from '../features/settings/GatewaySection.vue'
import RetentionSection from '../features/settings/RetentionSection.vue'
import StatusSection from '../features/settings/StatusSection.vue'
import { useAccount } from '../features/settings/account.ts'
import { useSettingsFeedback } from '../features/settings/feedback.ts'
import { useGatewaySettings } from '../features/settings/gateway.ts'
import MemorySummary from '../features/settings/MemorySummary.vue'
import { useMemoryStatus } from '../features/settings/memory.ts'
import { useSystemStatus } from '../features/settings/status.ts'
import { useConfigTransfer } from '../features/settings/transfer.ts'
import type { SettingsSection } from '../types'

const props = defineProps<{ username: string; section: SettingsSection }>()
const emit = defineEmits<{ selectSection: [section: SettingsSection]; credentialsChanged: [username: string] }>()

const sections = computed<Array<{ key: SettingsSection; label: string }>>(() => [
  { key: 'gateway', label: t('gateway') }, { key: 'retention', label: t('retention') }, { key: 'account', label: t('account') },
  { key: 'config', label: t('config') }, { key: 'status', label: t('status') },
  { key: 'display', label: t('display') },
])

// Section components unmount on navigation. Drafts and pending requests belong to this page.
const feedback = useSettingsFeedback()
const { errors, saving, success } = feedback
const { settings, initialMemory, readError, outdated, probeNotice, retentionChanged, loadSettings, saveSettings, afterImport } = useGatewaySettings(feedback)
const memorySupported = computed(() => settings.value?.memory_limit_mib !== undefined)
const { memory, memoryStale, memoryUnsupported, refreshMemory } = useMemoryStatus(initialMemory, () =>
  memorySupported.value && (props.section === 'gateway' || props.section === 'status'),
)
const { importFailures, transfer } = useConfigTransfer(feedback, afterImport)
const { status, statusLoading, statusStale, maintenance, loadStatus, runMaintenance } = useSystemStatus(feedback, () => props.section)
const { credentials, resetCredentials, changeCredentials } = useAccount(
  feedback, () => props.username, username => emit('credentialsChanged', username),
)

function refreshStatus() {
  void loadStatus()
  void refreshMemory()
}

watch(() => props.section, (_, previous) => {
  if (previous === 'account') {
    resetCredentials()
    errors.account = ''
  }
  feedback.clearSuccess()
}, { flush: 'sync' })

onMounted(() => {
  void loadSettings()
  void loadStatus()
})
</script>

<template>
  <div class="settings-layout">
    <header class="page-header"><h1>{{ commonText('settings') }}</h1></header>
    <nav class="settings-nav" :aria-label="t('categories')">
      <button v-for="item in sections" :key="item.key" type="button" :aria-current="section === item.key ? 'page' : undefined"
        :class="{ active: section === item.key }" @click="emit('selectSection', item.key)">
        <SettingsIcon :name="item.key" />{{ item.label }}
      </button>
    </nav>
    <div class="settings-content">
      <p v-if="errors[section]" class="form-error" role="alert">{{ noticeText(errors[section]) }}</p>
      <div v-if="outdated && (section === 'gateway' || section === 'retention')" class="form-actions"><button class="button button--secondary" type="button" :disabled="saving" @click="loadSettings">{{ t('discardAndReload') }}</button></div>
      <PageErrors v-if="section === 'config'" :failures="importFailures" load-error="" error="" @dismiss="importFailures.splice($event, 1)" />
      <p v-if="success" class="success-banner" role="status">{{ success }}</p>

      <GatewaySection
        v-if="section === 'gateway'" :settings="settings" :read-error="readError" :saving="saving" :probe-notice="probeNotice"
        @retry="loadSettings" @save="saveSettings('gateway')"
      >
        <MemorySummary v-if="memorySupported" :unsupported="memoryUnsupported" :snapshot="memory" :stale="memoryStale" @refresh="refreshMemory" />
      </GatewaySection>
      <RetentionSection
        v-else-if="section === 'retention'" :settings="settings" :read-error="readError" :saving="saving"
        :retention-changed="retentionChanged" :outdated="outdated"
        :cleaning="maintenance === 'cleanup'" @retry="loadSettings" @save="saveSettings('retention')" @cleanup="runMaintenance('cleanup')"
      />
      <AccountSection
        v-else-if="section === 'account'" :username="username" :credentials="credentials" :saving="saving"
        @save="changeCredentials"
      />
      <ConfigSection v-else-if="section === 'config'" :transfer="transfer" :saving="saving" />
      <div v-else-if="section === 'display'" class="display-sections settings-narrow">
        <section class="panel settings-section">
          <h2><SettingsIcon name="display" />{{ commonText('display') }}</h2>
          <DisplayPreferences in-settings />
        </section>
        <section class="panel settings-section" data-log-columns>
          <h2>
            <SettingsIcon name="columns" />{{ columnPickerText('heading') }}
            <SettingHelp :label="columnPickerText('heading')" :text="columnPickerText('help')" />
          </h2>
          <ColumnPicker />
        </section>
      </div>
      <StatusSection
        v-else :status="status" :status-loading="statusLoading" :stale="statusStale" :maintenance="maintenance"
        @refresh="refreshStatus" @maintain="runMaintenance"
      >
        <MemorySummary v-if="memorySupported" expanded :unsupported="memoryUnsupported" :snapshot="memory" :stale="memoryStale" @refresh="refreshMemory" />
      </StatusSection>
    </div>
  </div>
</template>
