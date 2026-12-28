<script setup lang="ts">
import { commonText as t } from '../i18n/messages/common.ts'
import { onErrorCaptured, ref, watch } from 'vue'

const props = defineProps<{ resetKey?: string }>()

const failed = ref(false)
const errorMessage = ref('')

watch(() => props.resetKey, () => {
  failed.value = false
  errorMessage.value = ''
})

onErrorCaptured((error) => {
  failed.value = true
  errorMessage.value = error instanceof Error && error.message ? error.message : t('unknownRender')
  console.error('[page-render-error]', error)
  return false
})

function retry() {
  failed.value = false
  errorMessage.value = ''
}
</script>

<template>
  <section v-if="failed" class="panel empty-panel" role="alert">
    <strong>{{ t('renderError') }}</strong>
    <p>{{ t('renderHelp') }}<code>{{ errorMessage }}</code></p>
    <button class="button button--primary" type="button" @click="retry">{{ t('retry') }}</button>
  </section>
  <slot v-else />
</template>
