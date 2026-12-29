<script setup lang="ts">
import { ref } from 'vue'
import { ApiError } from '../../api.ts'
import { routeText as t } from '../../i18n/messages/routes.ts'
import type { Acknowledgement } from './health.ts'
import { acknowledge, acknowledging } from './useRouteHealth.ts'

defineProps<{ href: string; title: string; text: string; fullText?: string; ack?: Acknowledgement }>()
const emit = defineEmits<{ stale: []; revisit: [] }>()
const failed = ref(false)

// A second click on the same link does not fire hashchange.
function revisit(event: MouseEvent, href: string) {
  if (href === window.location.hash && !event.ctrlKey && !event.metaKey && !event.shiftKey && !event.altKey) emit('revisit')
}

async function confirm(ack: Acknowledgement) {
  failed.value = false
  try {
    await acknowledge(ack)
  } catch (reason) {
    if (reason instanceof ApiError && reason.status === 409) emit('stale')
    else failed.value = true
  }
}
</script>

<template>
  <li class="alert-row">
    <a :href="href" @click="revisit($event, href)"><strong>{{ title }}</strong><span class="table-subline" :title="fullText">{{ text }}<slot /></span></a>
    <button v-if="ack" class="button button--small button--secondary acknowledge" type="button" :disabled="acknowledging(ack)" @click="confirm(ack)">{{ t('acknowledge') }}</button>
    <span v-if="failed" class="ack-error" role="alert">{{ t('ackFailed') }}</span>
  </li>
</template>

<style scoped>
.alert-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 4px 12px;
  padding: 5px 20px;
  overflow-wrap: anywhere;
}
.alert-row + .alert-row { border-top: 1px solid var(--gw-line-soft); }
.alert-row > a {
  display: grid;
  grid-template-columns: minmax(120px, 28%) minmax(0, 1fr);
  gap: 2px 16px;
  align-items: baseline;
  padding-block: 6px;
  color: inherit;
  text-decoration: none;
  border-radius: 4px;
}
.alert-row .table-subline { margin: 0; font-size: 12.5px; }
.alert-row a strong { color: var(--alert-title-color, var(--accent-dark)); }
.alert-row a:is(:hover, :focus-visible) strong {
  color: var(--accent-dark);
  text-decoration: underline;
  text-underline-offset: 3px;
}
.alert-row .ack-error { grid-column: 1 / -1; color: var(--red); }
@media (max-width: 760px) {
  .alert-row { padding-inline: 12px; }
  .acknowledge { min-height: 36px; }
  .alert-row > a { grid-template-columns: minmax(0, 1fr); }
}
@media (max-width: 420px) {
  .alert-row { gap: 4px 8px; padding-block: 8px; }
  .acknowledge { min-height: 40px; padding-inline: 9px; }
}
</style>
