<script setup lang="ts">
import { computed } from 'vue'
import StatusPill from './StatusPill.vue'
import { diagnosticReason, httpStatusLabel, requestOutcome } from '../diagnostics.ts'
import type { AttemptDiagnostics, UnfinishedState } from '../types.ts'

const props = withDefaults(defineProps<{
  success: boolean
  diagnostics?: AttemptDiagnostics
  state?: UnfinishedState
  httpStatus?: number | null
  showHttp?: boolean
  showReason?: boolean
  httpPrefix?: string
}>(), { showHttp: true, showReason: false, httpPrefix: '' })
const outcome = computed(() => requestOutcome(props.success, props.diagnostics, props.state))
const reason = computed(() => diagnosticReason(props.diagnostics?.error_code))
</script>

<template>
  <div class="request-outcome">
    <StatusPill :value="outcome.tone" :label="outcome.label" :title="outcome.description" />
    <span v-if="showHttp && !state" class="request-http">{{ httpPrefix }}{{ httpStatusLabel(httpStatus) }}</span>
    <small v-if="showReason && reason" class="request-reason">{{ reason }}</small>
  </div>
</template>
