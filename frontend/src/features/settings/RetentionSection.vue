<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import type { GatewaySettings } from './gateway.ts'
import SettingsIcon from './SettingsIcon.vue'
import SettingHelp from '../../components/SettingHelp.vue'
import SettingLabel from '../../components/SettingLabel.vue'
import SettingsUnavailable from './SettingsUnavailable.vue'

defineProps<{
  settings: GatewaySettings | null
  readError: string | null
  saving: boolean
  cleaning: boolean
  retentionChanged: boolean
  outdated: boolean
}>()
const emit = defineEmits<{ retry: []; save: []; cleanup: [] }>()
</script>

<template>
  <section class="panel settings-section settings-narrow">
    <h2><SettingsIcon name="retention" />{{ t('retentionTitle') }}</h2>
    <SettingsUnavailable v-if="!settings" :error="readError" @retry="emit('retry')" />
    <form v-else data-help-rows @submit.prevent="emit('save')">
      <div class="setting-row">
        <SettingLabel field="log-retention" :label="t('daysLabel')" :help="t('retentionHelp')" />
        <div class="setting-unit">
          <input id="log-retention" v-model.number="settings.metadata_retention_days" type="number"
            min="1" max="3650" required aria-describedby="log-retention-help retention-effect" />
          <span>{{ t('dayUnit') }}</span>
        </div>
      </div>
      <div class="setting-row">
        <div class="setting-label">{{ t('cleanupSchedule') }}<SettingHelp :label="t('cleanupSchedule')" :text="t('cleanExplanation')" /></div>
        <span>{{ t('daily') }}</span>
      </div>
      <p id="retention-effect">{{ t('retentionEffect') }}</p>
      <p v-if="retentionChanged || outdated || saving" class="inline-warning" role="status">{{ t('storedDays') }}{{ outdated || saving ? t('checkSave') : t('saveFirst') }}</p>
      <div class="settings-actions">
        <button class="button button--secondary" type="button" :disabled="cleaning" @click="emit('cleanup')">{{ cleaning ? t('cleaning') : t('cleanNow') }}</button>
        <button class="button button--primary" type="submit" :disabled="saving">{{ t('saveRetention') }}</button>
      </div>
    </form>
    <details class="settings-guide">
      <summary>{{ t('logs') }}</summary>
      <p>{{ t('logsHelp') }}</p>
    </details>
  </section>
</template>

<style scoped>
#retention-effect { color: var(--amber); margin: 12px 0; }
</style>
