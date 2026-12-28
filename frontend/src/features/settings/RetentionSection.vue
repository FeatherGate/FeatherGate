<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import type { GatewaySettings } from './gateway.ts'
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
  <section class="panel settings-section">
    <header><p class="eyebrow">Retention</p><h2>{{ t('retentionTitle') }}</h2><p>{{ t('retentionHelp') }}</p></header>
    <SettingsUnavailable v-if="!settings" :error="readError" @retry="emit('retry')" />
    <form v-else class="form-stack" @submit.prevent="emit('save')">
      <label>{{ t('daysLabel') }}<input v-model.number="settings.metadata_retention_days" type="number" min="1" max="3650" required /></label>
      <div class="read-only-box"><span>{{ t('logs') }}</span><small>{{ t('logsHelp') }}</small></div>
      <div class="privacy-note"><strong>{{ t('daily') }}</strong><span>{{ t('cleanExplanation') }}</span></div>
      <p v-if="retentionChanged || outdated || saving" class="inline-warning" role="status">{{ t('storedDays') }}{{ outdated || saving ? t('checkSave') : t('saveFirst') }}</p>
      <div class="form-actions">
        <button class="button button--secondary" type="button" :disabled="cleaning" @click="emit('cleanup')">{{ cleaning ? t('cleaning') : t('cleanNow') }}</button>
        <button class="button button--primary" type="submit" :disabled="saving">{{ t('saveRetention') }}</button>
      </div>
    </form>
  </section>
</template>
