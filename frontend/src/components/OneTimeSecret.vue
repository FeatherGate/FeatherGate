<script setup lang="ts">
import { commonText as t } from '../i18n/messages/common.ts'
import { shallowRef } from 'vue'
import { secrets } from '../secrets'
import ModalDialog from './ModalDialog.vue'

// The one that was copied, as another may take its place at any time.
const copied = shallowRef<unknown>(null)

async function copy() {
  const [secret] = secrets.value
  await navigator.clipboard.writeText(secret.value)
  copied.value = secret
  window.setTimeout(() => (copied.value = null), 1500)
}

function putAway() {
  secrets.value = secrets.value.slice(1)
}
</script>

<template>
  <!-- It may appear over a dialog being filled in, so a stray Escape must not dismiss it. -->
  <ModalDialog v-if="secrets.length" front dirty :title="secrets[0].title" @close="putAway">
    <div class="secret-once"><p class="inline-warning"><strong>{{ t('oneTime') }}</strong>{{ t('oneTimeHint') }}</p><code>{{ secrets[0].value }}</code><button class="button button--primary button--block" type="button" @click="copy">{{ copied === secrets[0] ? t('copied') : t('copy') }}</button></div>
    <template #footer><button class="button button--quiet" type="button" @click="putAway">{{ t('stored') }}</button></template>
  </ModalDialog>
</template>
