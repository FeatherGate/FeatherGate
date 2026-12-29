<script setup lang="ts">
import SettingLabel from './SettingLabel.vue'
import { computed, ref, useId } from 'vue'
import { language, setLanguage, storageUnavailable } from '../i18n/core.ts'
import { browserTimeZone, businessTimeZone, formatBound, setTimeZone, zonePreference } from '../i18n/time.ts'
import { commonText as t } from '../i18n/messages/common.ts'

defineProps<{ inSettings?: boolean }>()
const id = useId()
const example = new Date().toISOString()
const name = ref('')
const invalid = ref(false)

function applyNamedZone() {
  const value = name.value.trim()
  invalid.value = !value || ['local', 'gateway'].includes(value) || !setTimeZone(value)
  if (!invalid.value) name.value = ''
}
const zones = computed(() => {
  const choices = Intl.supportedValuesOf?.('timeZone') ?? ['America/Los_Angeles', 'America/New_York', 'Asia/Tokyo', 'Europe/London']
  return [...new Set([...choices, zonePreference.value])].filter(name => !['UTC', 'gateway', 'local'].includes(name)).sort()
})
</script>

<template>
  <div class="form-stack display-preferences" data-help-rows>
    <div :class="{ 'setting-row': inSettings }">
      <SettingLabel :field="id + '-lang'" :label="t('language')" :help="t('languageHelp')" />
      <select :id="id + '-lang'" :aria-describedby="id + '-lang-help'" :value="language" :aria-label="t('language')" data-preference="language" @change="setLanguage(($event.target as HTMLSelectElement).value === 'en' ? 'en' : 'zh-CN')">
        <option value="zh-CN" lang="zh-CN">简体中文</option>
        <option value="en" lang="en">English</option>
      </select>
    </div>
    <div :class="{ 'setting-row': inSettings }">
      <SettingLabel :field="id + '-zone'" :label="t('zone')" :help="t('preferencesNote', { zone: businessTimeZone })" />
      <select :id="id + '-zone'" :aria-describedby="id + '-zone-help'" :value="zonePreference" :aria-label="t('zone')" data-preference="zone" @change="setTimeZone(($event.target as HTMLSelectElement).value)">
        <optgroup :label="t('defaultGroup')">
          <option value="gateway">{{ t('defaultZone', { zone: businessTimeZone }) }}</option>
          <option value="local">{{ t('browserZone', { zone: browserTimeZone }) }}</option>
          <option value="UTC">UTC</option>
        </optgroup>
        <optgroup :label="t('zones')">
          <option v-for="zone in zones" :key="zone" :value="zone">{{ zone }}</option>
        </optgroup>
      </select>
    </div>
    <details class="zone-entry">
      <summary>{{ t('customZone') }}</summary>
      <form @submit.prevent="applyNamedZone">
        <label>{{ t('zoneName') }}<input v-model="name" spellcheck="false" autocomplete="off" maxlength="80" placeholder="Europe/Paris" @input="invalid = false" /></label>
        <button type="submit" class="button button--secondary" :disabled="!name.trim()">{{ t('applyZone') }}</button>
      </form>
      <p v-if="invalid" class="form-error" role="alert">{{ t('invalidZone') }}</p>
    </details>
    <div class="read-only-box"><span>{{ t('timeExample') }}</span><strong>{{ formatBound(example) }}</strong></div>
    <p v-if="storageUnavailable" class="inline-warning" role="status">{{ t('memoryOnly') }}</p>
  </div>
</template>

<style scoped>
.display-preferences :deep(.setting-label label) { width: auto; }
.display-preferences > div:not(.setting-row) :deep(.setting-label) { margin-bottom: 6px; }
.display-preferences > .setting-row + .setting-row { margin-top: -16px; }
</style>
