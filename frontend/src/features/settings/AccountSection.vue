<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import { machineLabel } from '../../buildPreset.ts'
import PasswordRecovery from '../../components/PasswordRecovery.vue'
import type { Credentials } from './account.ts'

defineProps<{ username: string; credentials: Credentials; saving: boolean }>()
const emit = defineEmits<{ save: [] }>()
</script>

<template>
  <section class="panel settings-section">
    <header>
      <p class="eyebrow">Admin account</p>
      <h2>{{ t('admin') }}</h2>
      <p>{{ t('adminHelp') }}</p>
    </header>
    <form class="form-stack narrow-form" @submit.prevent="emit('save')">
      <label>{{ t('username') }}
        <input v-model="credentials.username" required autocomplete="username" autocapitalize="none" spellcheck="false" aria-describedby="username-help" />
        <small id="username-help">{{ t('currentName') }} <code>{{ username }}</code>{{ t('usernameRules') }}</small>
      </label>
      <label>{{ t('currentPassword') }}<input v-model="credentials.current_password" type="password" required autocomplete="current-password" /></label>
      <label>{{ t('newPassword') }}
        <input v-model="credentials.new_password" type="password" minlength="12" autocomplete="new-password" />
        <small>{{ t('passwordHelp') }}</small>
      </label>
      <label>{{ t('repeatPassword') }}<input v-model="credentials.confirm_password" type="password" :required="!!credentials.new_password" minlength="12" autocomplete="new-password" /></label>
      <div class="form-actions"><button class="button button--primary" type="submit" :disabled="saving">{{ saving ? t('saving') : t('signInAgain') }}</button></div>
      <div class="read-only-box">
        <span>{{ t('recovery') }}</span>
        <small>{{ t('localCommand', { machine: machineLabel }) }}</small>
        <PasswordRecovery />
        <small>{{ t('findFile') }}</small>
        <code>gateway admin credentials-path</code>
        <small>{{ t('createFile') }}</small>
        <code>gateway admin apply-credentials</code>
      </div>
    </form>
  </section>
</template>
