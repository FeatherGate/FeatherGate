import { reactive, ref } from 'vue'
import { noticeRef, type Notice } from '../../i18n/notice.ts'
import { latest } from '../../editor.ts'
import type { SettingsSection } from '../../types'

// Saving one section also blocks submissions from the others. Each section keeps its own error.
export function useSettingsFeedback() {
  const saving = ref(false)
  const errors = reactive<Partial<Record<SettingsSection, Notice>>>({})
  const success = noticeRef()
  const startNotice = latest()

  // A new notice supersedes both pending messages and timers, even for identical text.
  function clearSuccess() {
    success.value = ''
    return startNotice()
  }

  function showSuccess(message: Notice) {
    const current = startNotice()
    success.value = message
    window.setTimeout(() => { if (current()) clearSuccess() }, 2500)
    return current
  }

  return { saving, errors, success, clearSuccess, showSuccess }
}

export type SettingsFeedback = ReturnType<typeof useSettingsFeedback>
