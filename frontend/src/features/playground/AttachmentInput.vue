<script setup lang="ts">
import type { Attachment } from './attachment.ts'

defineProps<{ label: string; accept: string; removeLabel: string; attachment: Attachment | null; support: { confirmed: boolean; note: string } }>()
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
  <label>{{ label }}<input type="file" :accept="accept" @change="choose"></label>
  <div v-if="attachment" class="read-only-box">
    <span>{{ attachment.file.name }} · {{ (attachment.file.size / 1024 / 1024).toFixed(2) }} MiB</span>
    <slot />
    <button class="button button--small button--quiet" type="button" @click="emit('remove')">{{ removeLabel }}</button>
  </div>
  <p v-if="attachment" :class="support.confirmed ? 'muted' : 'inline-warning'">{{ support.note }}</p>
</template>
