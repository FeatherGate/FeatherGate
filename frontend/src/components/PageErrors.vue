<script setup lang="ts">
import { commonText as t } from '../i18n/messages/common.ts'
import { noticeText, type Notice } from '../i18n/notice.ts'
// `failures` are saves whose dialog is gone; nothing but the user removes them.
defineProps<{ failures: Notice[]; loadError: string; error: string }>()
const emit = defineEmits<{ dismiss: [index: number]; retry: [] }>()
</script>

<template>
  <div v-for="(message, index) in failures" :key="index" class="page-error"><p class="form-error" role="alert">{{ noticeText(message) }}</p><button class="button button--small button--quiet" type="button" @click="emit('dismiss', index)">{{ t('dismiss') }}</button></div>
  <div v-if="error" class="page-error"><p class="form-error" role="alert">{{ error }}</p></div>
  <div v-if="loadError" class="page-error"><p class="form-error" role="alert">{{ loadError }}</p><button class="button button--small button--secondary" type="button" @click="emit('retry')">{{ t('reload') }}</button></div>
</template>
