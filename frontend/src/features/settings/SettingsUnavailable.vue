<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
// Stands in for a settings form until the stored values are known, so that nothing can be saved.
// The error is null while they are being read.
defineProps<{ error: string | null }>()
const emit = defineEmits<{ retry: [] }>()
</script>

<template>
  <p v-if="error === null" class="empty-text">{{ t('loading') }}</p>
  <template v-else>
    <p class="form-error" role="alert">{{ t('cannotRead', { error }) }}</p>
    <div class="form-actions"><button class="button button--secondary" type="button" @click="emit('retry')">{{ t('retry') }}</button></div>
  </template>
</template>
