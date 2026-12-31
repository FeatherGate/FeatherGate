<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import { machineLabel } from '../../buildPreset.ts'
import SettingsIcon from './SettingsIcon.vue'
import PasswordRecovery from '../../components/PasswordRecovery.vue'
import type { Credentials } from './account.ts'

defineProps<{ username: string; credentials: Credentials; saving: boolean }>()
const emit = defineEmits<{ save: [] }>()
</script>

<template>
  <section class="panel settings-section settings-narrow">
    <h2><SettingsIcon name="account" />{{ t('admin') }}</h2>
    <form @submit.prevent="emit('save')">
      <div class="setting-row">
        <label for="admin-username">{{ t('username') }}</label>
        <input id="admin-username" v-model="credentials.username" required autocomplete="username"
          autocapitalize="none" spellcheck="false" />
      </div>
      <div class="setting-row">
        <label for="current-password">{{ t('currentPassword') }}</label>
        <input id="current-password" v-model="credentials.current_password" type="password" required
          autocomplete="current-password" />
      </div>
      <div class="setting-row">
        <label for="new-password">{{ t('newPassword') }}</label>
        <input id="new-password" v-model="credentials.new_password" type="password" minlength="12" autocomplete="new-password"
          :placeholder="t('passwordHint')" />
      </div>
      <div class="setting-row">
        <label for="repeat-password">{{ t('repeatPassword') }}</label>
        <input id="repeat-password" v-model="credentials.confirm_password" type="password" :required="!!credentials.new_password"
          minlength="12" autocomplete="new-password" />
      </div>
      <div class="settings-actions">
        <span>{{ t('adminHelp') }}</span>
        <button class="button button--primary" type="submit" :disabled="saving">{{ saving ? t('saving') : t('signInAgain') }}</button>
      </div>
    </form>
    <details class="settings-guide">
      <summary>{{ t('recovery') }}</summary>
      <div class="read-only-box">
        <strong>{{ t('currentName') }} · {{ username }}</strong>
        <p>{{ t('localCommand', { machine: machineLabel }) }}</p>
        <PasswordRecovery />
        <p>{{ t('findFile') }}</p>
        <code>gateway admin credentials-path</code>
        <p>{{ t('createFile') }}</p>
        <code>gateway admin apply-credentials</code>
      </div>
    </details>
  </section>
</template>
