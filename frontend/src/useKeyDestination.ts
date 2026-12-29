import { computed, ref, watch } from 'vue'
import { commonText as t } from './i18n/messages/common.ts'

// Presets and manually typed URLs share the same form. Switching servers must
// be noticeable without clearing a draft or displaying any part of its key.
export function useKeyDestination(form: { base_url: string; api_key: string }) {
  const origin = computed(() => URL.canParse(form.base_url) ? new URL(form.base_url).origin : '')
  const enteredAt = ref('')
  watch(() => form.api_key, () => {
    enteredAt.value = form.api_key ? origin.value : ''
  }, { flush: 'sync' })

  return computed(() => form.api_key && origin.value && origin.value !== enteredAt.value
    ? t('destinationChanged') : '')
}
