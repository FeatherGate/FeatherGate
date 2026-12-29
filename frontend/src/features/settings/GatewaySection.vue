<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import type { DirectiveBinding } from 'vue'
import { validMemoryDraft } from './memory.ts'
import type { GatewaySettings } from './gateway.ts'
import SettingLabel from '../../components/SettingLabel.vue'
import SettingsIcon from './SettingsIcon.vue'
import ProbeSummary from './ProbeSummary.vue'
import SettingsUnavailable from './SettingsUnavailable.vue'

const props = defineProps<{ settings: GatewaySettings | null; readError: string | null; saving: boolean; probeNotice: string }>()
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

// The total is the only optional timer. Keep DOM keys independent of the locale.
const timeouts = [
  { field: 'request_body_timeout_sec', label: 'timeoutBody', help: 'uploadHelp' },
  { field: 'connect_timeout_sec', label: 'timeoutConnect', help: 'connectHelp' },
  { field: 'failover_after_sec', label: 'timeoutFailover', help: 'failoverHelp' },
  { field: 'stream_idle_timeout_sec', label: 'timeoutIdle', help: 'idleHelp' },
  { field: 'max_duration_sec', label: 'timeoutTotal', help: 'totalHelp' },
] as const
</script>

<template>
  <section v-if="!settings" class="panel settings-section">
    <SettingsUnavailable :error="readError" @retry="emit('retry')" />
  </section>
  <form v-else id="gateway-settings-form" @submit.prevent="emit('save')">
    <div class="gateway-limits">
      <section class="panel settings-section" data-help-rows>
        <h2><SettingsIcon name="clock" />{{ t('timeouts') }}</h2>
        <div v-for="{ field, label, help } in timeouts" :key="field" class="setting-row">
          <SettingLabel :field="field" :label="t(label)" :help="t(help)" />
          <div class="setting-unit">
            <input v-model.number="settings[field]" :id="field" type="number"
              :min="field === 'max_duration_sec' ? 0 : 1" :max="field === 'max_duration_sec' ? 86400 : 3600"
              :required="field !== 'max_duration_sec'" :placeholder="field === 'max_duration_sec' ? t('unlimited') : undefined"
              :aria-describedby="field + '-help'" />
            <span>{{ t('secondUnit') }}</span>
          </div>
        </div>
      </section>
      <section v-if="settings.memory_limit_mib !== undefined" class="panel settings-section" data-memory-settings>
        <h2><SettingsIcon name="memory" />{{ t('memoryManagement') }}</h2>
        <div class="setting-row">
          <SettingLabel field="memory-limit-mib" :label="t('memoryLimit')" :help="t('memoryHelp')" />
          <div class="setting-unit">
            <input id="memory-limit-mib" type="text" inputmode="numeric" :value="settings.memory_limit_mib"
              v-memory-validity="validMemoryDraft(settings.memory_limit_mib) ? '' : t('invalidMemoryLimit')"
              :placeholder="t('memoryAuto')" aria-describedby="memory-limit-mib-help" @input="editMemory" />
            <span>MiB</span>
          </div>
        </div>
        <slot />
      </section>
    </div>

    <section v-if="settings.health_probes" class="panel settings-section probe-settings" data-health-probes>
      <h2><SettingsIcon name="status" />{{ t('healthProbes') }}</h2>
      <div class="probe-policy">
        <div>
          <div class="setting-row">
            <SettingLabel field="probe-catalog" :label="t('probeCatalog')" :help="t('probeCatalogHelp')" />
            <input id="probe-catalog" class="setting-switch" type="checkbox" v-model="settings.health_probes.catalog_enabled" :disabled="saving"
              aria-describedby="probe-catalog-help" />
          </div>
          <div class="setting-row">
            <SettingLabel field="probe-text" :label="t('probeText')" :help="t('probeTextHelp')" />
            <input id="probe-text" class="setting-switch" type="checkbox" v-model="settings.health_probes.text_enabled" :disabled="saving"
              aria-describedby="probe-text-help probe-cost-warning" />
          </div>
          <p id="probe-cost-warning" class="inline-warning">
            <strong>{{ t('probeCharge') }}</strong> {{ t('probeChargeDetail') }}
            <strong v-if="probeNotice" data-probe-notice role="status">{{ probeNotice }}</strong>
          </p>
        </div>
        <div>
          <div class="setting-row">
            <SettingLabel field="probe-daily-limit" :label="t('probeDaily')" :help="t('probeDailyHelp')" />
            <div class="setting-unit">
              <input id="probe-daily-limit" type="number" v-model.number="settings.health_probes.daily_limit" :disabled="saving"
                min="1" max="1000" required aria-describedby="probe-daily-limit-help probe-limit-note" />
              <span>{{ t('probeUnit') }}</span>
            </div>
          </div>
          <div class="setting-row">
            <SettingLabel field="probe-incident-limit" :label="t('probeIncident')" :help="t('probeIncidentHelp')" />
            <div class="setting-unit">
              <input id="probe-incident-limit" type="number" v-model.number="settings.health_probes.incident_limit" :disabled="saving"
                min="1" max="32" required aria-describedby="probe-incident-limit-help probe-limit-note" />
              <span>{{ t('probeUnit') }}</span>
            </div>
          </div>
          <p id="probe-limit-note">{{ t('probeLimitNote') }}</p>
        </div>
      </div>
      <ProbeSummary />
    </section>

    <section class="panel settings-section network-access">
      <div class="setting-row">
        <SettingsIcon name="network" />
        <SettingLabel field="allow-private" :label="t('allowPrivate')" :help="t('privateHelp')" />
        <input id="allow-private" class="setting-switch" type="checkbox" v-model="settings.allow_private_upstreams"
          :aria-describedby="settings.allow_private_upstreams ? 'allow-private-help private-warning' : 'allow-private-help'" />
      </div>
      <p v-if="settings.allow_private_upstreams" id="private-warning" class="inline-warning" role="status">{{ t('privateWarning') }}</p>
    </section>
    <div class="settings-actions">
      <span>{{ t('effectiveAfterSave') }}</span>
      <button class="button button--primary" type="submit" :disabled="saving">{{ t('saveGateway') }}</button>
    </div>
  </form>
</template>

<style scoped>
.gateway-limits { display: grid; gap: 18px; grid-template-columns: repeat(auto-fit, minmax(min(100%, 388px), 1fr)); }
.probe-settings, .network-access { margin-top: 18px; }
.probe-policy { display: grid; gap: 14px 36px; grid-template-columns: repeat(auto-fit, minmax(min(100%, 350px), 1fr)); }
.probe-policy > div { min-width: 0; }
.probe-policy p { margin: 0; font-size: 13px; }
[data-probe-notice] { display: block; margin-top: 4px; }
#probe-limit-note { padding-block: 9px; color: var(--ink-soft); }
.network-access { padding-block: 0; }
.network-access .setting-row { gap: 10px; min-height: 68px; }
.network-access .setting-label { flex: 1; }
.setting-switch {
  appearance: none;
  flex: none;
  width: 42px;
  min-height: 24px;
  margin: 0;
  padding: 3px;
  background: var(--gw-ink-3);
  border: none;
  border-radius: 24px;
  cursor: pointer;
}
.setting-switch::before {
  content: '';
  display: block;
  width: 18px;
  height: 18px;
  background: white;
  box-shadow: var(--shadow);
  border-radius: 50%;
}
.setting-switch:disabled { cursor: not-allowed; opacity: .65; }
.setting-switch:checked { background: var(--accent-dark); }
.setting-switch:checked::before { transform: translateX(18px); }
.setting-switch:focus-visible { outline: 2px solid var(--accent-dark); outline-offset: 3px; }
#private-warning { margin: 0 0 16px; }
@media (forced-colors: active) {
  .setting-switch { appearance: auto; }
  .setting-switch::before { display: none; }
}
</style>
