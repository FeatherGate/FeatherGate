<script setup lang="ts">
import { routeText as t } from '../../i18n/messages/routes.ts'
import type { RouteForm } from './routeForm.ts'

defineProps<{ form: RouteForm }>()
</script>

<template>
  <fieldset>
    <legend>{{ t('timeouts') }}</legend>
    <div class="form-grid form-grid--three">
      <label>Connect<input v-model="form.connect_timeout_sec" type="number" min="1" max="3600"></label>
      <label>{{ t('fallback') }}<input v-model="form.first_token_timeout_sec" type="number" min="1" max="3600"></label>
      <label>{{ t('total') }}<input v-model="form.total_timeout_sec" type="number" min="1" max="86400"></label>
    </div>
  </fieldset>
</template>
