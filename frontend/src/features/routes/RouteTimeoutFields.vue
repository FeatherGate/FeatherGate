<script setup lang="ts">
import SettingHelp from '../../components/SettingHelp.vue'
import FormField from '../../components/FormField.vue'
import { routeText as t } from '../../i18n/messages/routes.ts'
import type { RouteForm } from './routeForm.ts'

defineProps<{ form: RouteForm }>()

const timeouts = [
  { key: 'connect_timeout_sec', label: 'connect', max: 3600 },
  { key: 'first_token_timeout_sec', label: 'fallback', max: 3600 },
  { key: 'total_timeout_sec', label: 'total', max: 86400 },
] as const
</script>

<template>
  <fieldset class="form-stack">
    <legend>{{ t('timeouts') }} <SettingHelp :label="t('timeouts')" :text="t('timeoutsHelp')" /></legend>
    <div class="form-grid form-grid--three">
      <FormField v-for="{ key, label, max } in timeouts" :key="key" :label="t(label)" v-slot="control">
        <input v-bind="control" v-model="form[key]" type="number" min="1" :max="max" :placeholder="t('global')">
      </FormField>
    </div>
  </fieldset>
</template>
