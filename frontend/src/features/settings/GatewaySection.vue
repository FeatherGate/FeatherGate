<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import type { DirectiveBinding } from 'vue'
import { validMemoryDraft } from './memory.ts'
import type { GatewaySettings } from './gateway.ts'
import SettingsUnavailable from './SettingsUnavailable.vue'

const props = defineProps<{ settings: GatewaySettings | null; readError: string | null; saving: boolean }>()
const emit = defineEmits<{ retry: []; save: [] }>()

// Keep partial input across section changes. A number field reports unfinished
// text such as "1e" as an empty string, which would silently select automatic.
function editMemory(event: Event) {
  const raw = (event.target as HTMLInputElement).value
  if (props.settings) props.settings.memory_limit_mib = /^\d{1,7}$/.test(raw) ? Number(raw) : raw
}
function vMemoryValidity(el: HTMLInputElement, { value }: DirectiveBinding<string>) {
  el.setCustomValidity(value)
}
</script>

<template>
  <section class="panel settings-section">
    <header><p class="eyebrow">Gateway</p><h2>{{ t(settings?.memory_limit_mib === undefined ? 'timeouts' : 'gatewayLimits') }}</h2><p>{{ t('timeoutsHelp') }}</p></header>
    <SettingsUnavailable v-if="!settings" :error="readError" @retry="emit('retry')" />
    <div v-if="settings" class="form-stack">
      <label>{{ t('upload') }}<input v-model.number="settings.request_body_timeout_sec" type="number" min="1" max="3600" required form="gateway-settings-form" aria-describedby="request-body-timeout-help" /></label>
      <p id="request-body-timeout-help">{{ t('uploadHelp') }}</p>
      <p>{{ t('timeoutRules') }}</p>
    </div>
    <form v-if="settings" id="gateway-settings-form" class="form-stack" @submit.prevent="emit('save')">
      <div class="form-grid form-grid--three">
        <label>{{ t('connect') }}<input v-model.number="settings.connect_timeout_sec" type="number" min="1" max="3600" required /></label>
        <label>{{ t('failover') }}<input v-model.number="settings.failover_after_sec" type="number" min="1" max="3600" required /></label>
        <label>{{ t('total') }}<input v-model.number="settings.max_duration_sec" type="number" min="0" max="86400" :placeholder="t('unlimited')" /></label>
      </div>
      <div class="form-stack">
        <div class="form-grid"><label><span>{{ t('streamIdle') }}</span><input v-model.number="settings.stream_idle_timeout_sec" type="number" min="1" max="3600" required aria-describedby="stream-timeout-help" /></label></div>
        <p id="stream-timeout-help">{{ t('idleHelp') }}</p>
      </div>
      <section v-if="settings.memory_limit_mib !== undefined" class="memory-setting" data-memory-settings aria-labelledby="memory-setting-label">
        <div class="memory-fields">
          <label>
            <span id="memory-setting-label">{{ t('memoryLimit') }} (MiB)</span>
            <input id="memory-limit-mib" type="text" inputmode="numeric" :value="settings.memory_limit_mib"
              v-memory-validity="validMemoryDraft(settings.memory_limit_mib) ? '' : t('invalidMemoryLimit')"
              :placeholder="t('memoryAuto')" aria-describedby="memory-help" @input="editMemory" />
          </label>
          <p id="memory-help">{{ t('memoryHelp') }} {{ t('memorySoft') }}</p>
        </div>
        <slot />
      </section>
      <label class="toggle-row"><input v-model="settings.allow_private_upstreams" type="checkbox" /><span><strong>{{ t('allowPrivate') }}</strong><small>{{ t('privateHelp') }}</small></span></label>
      <div class="form-actions"><button class="button button--primary" type="submit" :disabled="saving">{{ t('saveGateway') }}</button></div>
    </form>
  </section>
</template>

<style scoped>
#gateway-settings-form { margin-top: 16px; }
.memory-setting { display: grid; gap: 14px; border-block: 1px solid var(--line); padding-block: 18px; }
.memory-fields { display: grid; grid-template-columns: minmax(160px, 28%) 1fr; gap: 16px; align-items: center; }
.memory-fields p { margin: 0; font-size: 12.5px; line-height: 1.6; color: var(--ink-soft); }
@media (max-width: 800px) {
  .memory-fields { grid-template-columns: minmax(0, 1fr); gap: 6px; }
}
</style>
