<script setup lang="ts">
import { ref, shallowRef } from 'vue'
import SettingLabel from '../components/SettingLabel.vue'
import PasswordRecovery from '../components/PasswordRecovery.vue'
import { language, setLanguage, localizedError } from '../i18n/core.ts'
import { commonText as t } from '../i18n/messages/common.ts'
import { errorMessage } from '../format.ts'
import { api, jsonBody, setCsrfToken } from '../api'
import type { SessionResponse } from '../types'

const props = defineProps<{ updatedUsername?: string }>()
const emit = defineEmits<{ authenticated: [session: SessionResponse] }>()
const username = ref(props.updatedUsername || 'admin')
const password = ref('')
const loading = ref(false)
const error = shallowRef<unknown>(null)

async function submit() {
  loading.value = true
  error.value = null
  try {
    const payload = await api<SessionResponse | { username: string; must_change_password: boolean }>('/auth/login', {
      method: 'POST',
      body: jsonBody({ username: username.value, password: password.value }),
    })
    const session: SessionResponse = 'authenticated' in payload
      ? payload
      : { authenticated: true, user: { username: payload.username, must_change_password: payload.must_change_password } }
    setCsrfToken(session.csrf_token)
    password.value = ''
    emit('authenticated', session)
  } catch (reason) {
    error.value = reason ?? localizedError(() => t('loginFailed'))
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <main class="login-layout">
    <section class="login-intro">
      <img class="login-wordmark" src="../../../assets/brand/feathergate-dark.svg?inline" alt="FeatherGate" width="201" height="40" />
      <h1>{{ t('intro1') }}<br />{{ t('intro2') }}</h1>
      <p>{{ t('introBody') }}</p>
      <div class="signal-line" aria-hidden="true"><i /><i /><i /><span /></div>
    </section>

    <section class="login-card">
      <div class="login-tools">
        <img src="../../../assets/brand/mark.svg?inline" alt="" width="40" height="40" />
        <button class="display-trigger" type="button" :lang="language === 'en' ? 'zh-CN' : 'en'" @click="setLanguage(language === 'en' ? 'zh-CN' : 'en')">
          {{ language === 'en' ? '简体中文' : 'English' }}
        </button>
      </div>
      <h2>{{ t('login') }}</h2>
      <p v-if="updatedUsername" class="success-banner" role="status">{{ t('updated') }}</p>
      <form @submit.prevent="submit">
        <div class="form-field">
          <SettingLabel field="login-name" :label="t('username')" :help="t('usernameHelp')" />
          <input id="login-name" v-model="username" required autofocus autocomplete="username" autocapitalize="none" spellcheck="false"
            aria-describedby="login-name-help" :placeholder="t('userPlaceholder')" />
        </div>
        <div class="form-field">
          <SettingLabel field="login-password" :label="t('password')" :help="t('passwordHelp')" />
          <input id="login-password" v-model="password" type="password" required autocomplete="current-password"
            aria-describedby="login-password-help" :placeholder="t('passwordPlaceholder')" />
        </div>
        <p v-if="error" class="form-error" role="alert">{{ errorMessage(error) }}</p>
        <button class="button button--primary button--block" type="submit" :disabled="loading || !username || !password">
          {{ loading ? t('checking') : t('enter') }}
        </button>
      </form>
      <details class="login-footnote">
        <summary>{{ t('forgot') }}</summary>
        <div class="read-only-box"><PasswordRecovery /></div>
      </details>
    </section>
  </main>
</template>
