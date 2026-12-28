import { settingsText as t } from '../../i18n/messages/settings.ts'
import { reactive } from 'vue'
import { api, jsonBody } from '../../api.ts'
import { errorNotice } from '../../format.ts'
import type { SettingsFeedback } from './feedback.ts'

function initialCredentials(username: string) {
  return { username, current_password: '', new_password: '', confirm_password: '' }
}

export type Credentials = ReturnType<typeof initialCredentials>

export function useAccount({ saving, errors }: SettingsFeedback, currentUsername: () => string, changed: (username: string) => void) {
  const credentials = reactive(initialCredentials(currentUsername()))

  function resetCredentials() {
    Object.assign(credentials, initialCredentials(currentUsername()))
  }

  async function changeCredentials() {
    if (saving.value) return
    errors.account = ''
    const { username, current_password, new_password, confirm_password } = credentials
    const rename = username !== currentUsername()
    if (!current_password) { errors.account = () => t('required'); return }
    if (rename && !/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(username)) { errors.account = () => t('nameInvalid'); return }
    if (new_password !== confirm_password) { errors.account = () => t('mismatch'); return }
    if (!rename && !new_password) { errors.account = () => t('noChange'); return }
    if (new_password && new_password.length < 12) { errors.account = () => t('tooShort'); return }
    if (new_password === current_password) { errors.account = () => t('unchanged'); return }
    saving.value = true
    try {
      const result = await api<{ username: string }>('/auth/change-credentials', {
        method: 'POST',
        body: jsonBody({ current_password, new_username: rename ? username : undefined, new_password: new_password || undefined }),
      })
      resetCredentials()
      changed(result.username)
    } catch (reason) { errors.account = errorNotice(reason) }
    finally { saving.value = false }
  }

  return { credentials, resetCredentials, changeCredentials }
}
