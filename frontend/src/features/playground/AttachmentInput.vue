<script setup lang="ts">
import FormField from '../../components/FormField.vue'
import type { Attachment } from './attachment.ts'

defineProps<{ label: string; help: string; accept: string; removeLabel: string; attachment: Attachment | null; support: { confirmed?: boolean; note: string } }>()
const emit = defineEmits<{ select: [file: File]; remove: [] }>()

function choose(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  emit('select', file)
  // The box below names the file; an empty input lets the same file be chosen again.
  input.value = ''
}
</script>

<template>
  <div class="attachment">
    <FormField :label="label" :help="help" v-slot="control">
      <input v-bind="control" type="file" :accept="accept" @change="choose">
    </FormField>
    <div v-if="attachment" class="read-only-box">
      <span>{{ attachment.file.name }} · {{ (attachment.file.size / 1024 / 1024).toFixed(2) }} MiB</span>
      <slot />
      <button class="button button--small button--quiet" type="button" @click="emit('remove')">{{ removeLabel }}</button>
    </div>
    <p v-if="attachment" :class="support.confirmed === false ? 'inline-warning' : 'field-help'" role="status">{{ support.note }}</p>
  </div>
</template>

<style scoped>
.attachment, .read-only-box { display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; overflow-wrap: anywhere; }
input[type=file] { padding: 6px 8px; font-size: 12.5px; }
</style>
