<script setup lang="ts">
import { playgroundOutputText as t } from '../../i18n/messages/playgroundOutput.ts'
import { computed } from 'vue'
import TableWrap from '../../components/TableWrap.vue'
import type { Decision } from './result.ts'

const props = defineProps<{ answers: Decision[] }>()

function typeLabel(type: unknown) {
  return type === 'choice' || type === 'predicate' || type === 'score' ? t(type) : String(type ?? '—')
}
const percent = (value: unknown) => (typeof value === 'number' && Number.isFinite(value) ? `${Math.round(value * 100)}%` : '—')

interface Probability { value?: unknown; level?: unknown; name?: unknown; probability: number }
function probabilities(list: unknown): string {
  return (Array.isArray(list) ? list as Probability[] : []).filter((item) => typeof item?.probability === 'number')
    .sort((a, b) => b.probability - a.probability)
    .map((item) => `${item.value ?? item.level ?? item.name ?? '?'} ${percent(item.probability)}`).join(' · ')
}

// An answer of an unknown shape is shown as it came.
function describe(answer: Decision): { text: string; detail?: string; raw?: boolean } {
  const { type, choice, probability, score } = answer
  if (type === 'choice') return { text: String(choice ?? '—'), detail: probabilities(answer.probabilities) }
  if (type === 'predicate' && typeof probability === 'number') return { text: probability >= 0.5 ? t('yes', { percent: percent(probability) }) : t('no', { percent: percent(1 - probability) }) }
  if (type === 'score' && typeof score === 'number') return { text: score.toFixed(2), detail: probabilities(answer.probabilities) }
  return { text: JSON.stringify(answer), raw: true }
}
const rows = computed(() => props.answers.map((answer, index) => ({
  name: String(answer.name ?? `#${index + 1}`), type: typeLabel(answer.type), result: describe(answer), confidence: percent(answer.confidence),
})))
</script>

<template>
  <div class="gw-playground-decisions">
    <TableWrap v-if="rows.length">
      <table>
        <thead><tr><th>{{ t('question') }}</th><th>{{ t('type') }}</th><th>{{ t('result') }}</th><th class="gw-num">{{ t('confidence') }}</th></tr></thead>
        <tbody>
          <tr v-for="({ name, type, result, confidence }, index) in rows" :key="index">
            <td><code>{{ name }}</code></td>
            <td>{{ type }}</td>
            <td><code v-if="result.raw">{{ result.text }}</code><template v-else><strong>{{ result.text }}</strong><small v-if="result.detail !== undefined" class="table-subline">{{ result.detail }}</small></template></td>
            <td class="gw-num">{{ confidence }}</td>
          </tr>
        </tbody>
      </table>
    </TableWrap>
    <p v-else class="muted">{{ t('noAnswers') }}</p>
  </div>
</template>
