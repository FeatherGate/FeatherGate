<script setup lang="ts">
import FormField from '../../components/FormField.vue'
import { providerText } from '../../i18n/messages/providers.ts'
import { routeText as t } from '../../i18n/messages/routes.ts'
import type { RouteForm } from './routeForm.ts'

defineProps<{ form: RouteForm; upstreamModel: string; creating?: boolean }>()
</script>

<template>
  <fieldset class="form-stack">
    <legend>{{ t('basics') }}</legend>
    <div class="form-grid route-names">
      <FormField :label="creating ? providerText('alias') : t('alias')" :help="t('aliasHelp')" v-slot="control">
        <input v-bind="control" v-model.trim="form.route_alias" required spellcheck="false">
      </FormField>
      <div class="read-only-box">
        <span>{{ t('upstreamModel') }}</span>
        <code>{{ upstreamModel }}</code>
      </div>
    </div>
    <slot />
    <div class="toggle-grid">
      <FormField toggle :label="creating ? providerText('enableNow') : t('enable')" :help="t('disabledHint')" v-slot="control">
        <input v-bind="control" v-model="form.enabled" type="checkbox">
      </FormField>
      <FormField toggle :label="creating ? providerText('publicNow') : t('direct')" :help="t('directHint')" v-slot="control">
        <input v-bind="control" v-model="form.public_visible" type="checkbox">
      </FormField>
    </div>
    <span class="field-help" role="status">{{ !form.enabled ? t('paused') : form.public_visible ? t('directAccess') : t('groupAccess') }}</span>
  </fieldset>
</template>

<style scoped>
.route-names { align-items: end; }
.read-only-box { min-width: 0; }
</style>
