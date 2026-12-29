<script setup lang="ts">
import FormField from '../../components/FormField.vue'
import { routeText as t } from '../../i18n/messages/routes.ts'
import type { RouteForm } from './routeForm.ts'

defineProps<{ form: RouteForm }>()

const timeouts = [
  { key: 'connect_timeout_sec', label: 'connect', help: 'connectHelp', max: 3600 },
  { key: 'first_token_timeout_sec', label: 'fallback', help: 'fallbackHelp', max: 3600 },
  { key: 'total_timeout_sec', label: 'total', help: 'totalHelp', max: 86400 },
] as const
</script>

<template>
  <fieldset class="form-stack">
    <legend>{{ t('timeouts') }}</legend>
    <div class="form-grid form-grid--three">
      <FormField v-for="{ key, label, help, max } in timeouts" :key="key" :label="t(label)" :help="t(help)" v-slot="control">
        <input v-bind="control" v-model="form[key]" type="number" min="1" :max="max" :placeholder="t('global')">
      </FormField>
    </div>
  </fieldset>
</template>
