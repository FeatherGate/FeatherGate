<script setup lang="ts">
import { commonText as t } from '../i18n/messages/common.ts'
</script>

<template>
  <small>{{ t('resetEffect') }}</small>
  <small>{{ t('composeReset') }}</small>
  <code>docker compose exec gateway /gateway admin reset-password</code>
  <small>{{ t('binaryReset') }}</small>
  <code>gateway admin reset-password</code>
</template>
