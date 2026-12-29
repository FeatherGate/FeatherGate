<script setup lang="ts">
import { routeText as t } from '../../i18n/messages/routes.ts'
import { computed } from 'vue'
import { textConversationCapability } from '../../capabilities.ts'
import { formatFullDate, formatLimit } from '../../format.ts'
import { supportsImageOutput } from '../../playground.ts'
import type { Capability, Route } from '../../types.ts'
import { cooldown, healthSummary, isDegraded, type RouteHealth } from './health.ts'
import { priceNotes } from './pricing.ts'

const props = defineProps<{ route: Route; health?: RouteHealth; locked: boolean; busy: boolean }>()
const emit = defineEmits<{ edit: []; remove: [] }>()

const degraded = computed(() => isDegraded(props.route, props.health))
const cooling = computed(() => cooldown(props.health))
const cost = computed(() => {
  const { cost_type, input_price_nano: input, output_price_nano: output } = props.route
  if (cost_type === 'free') return { text: t('free'), tone: 'gw-free' }
  if (cost_type !== 'paid') return { text: t('unknown'), tone: 'muted' }
  return input == null || output == null ? { text: t('paidUnpriced'), tone: 'gw-warn-text' } : { text: `$${input / 1e9} / $${output / 1e9}`, tone: '' }
})

const capabilities = computed(() => {
  const c = props.route.capabilities
  const tiles: Array<[string, string, Capability]> = [
    [t('chatGlyph'), t('chat'), textConversationCapability(c)], [t('streamGlyph'), t('stream'), c.streaming], [t('toolsGlyph'), t('tools'), c.tools], [t('reasonGlyph'), t('reasoning'), c.reasoning],
    [t('imageGlyph'), t('image'), c.input_image], [t('audioGlyph'), t('audio'), c.input_audio], [t('drawGlyph'), t('draw'), c.output_image],
  ]
  return tiles.map(([glyph, name, value]) => ({ glyph, value, title: t('capabilityTitle', { name, status: t(value === 'supported' || value === 'unsupported' ? value : 'unknown') }) }))
})
</script>

<template>
  <tr :id="`route-${route.id}`" :class="{ 'gw-row-disabled': !route.enabled }">
    <td class="gw-req-cell gw-route-cell">
      <div class="gw-req-line"><strong :title="route.route_alias">{{ route.route_alias }}</strong></div>
      <small class="table-subline gw-req-line" :title="`${route.provider_name} · ${route.upstream_model}`"><span>{{ route.provider_name }}</span><span class="gw-sep">·</span><code>{{ route.upstream_model }}</code></small>
    </td>
    <td class="gw-route-state">
      <div class="gw-req-line"><span class="gw-dot" :class="route.enabled ? (degraded ? 'gw-dot--warn' : 'gw-dot--good') : 'gw-dot--off'" />{{ route.enabled ? t('enabled') : t('disabled') }}<span class="gw-tag">{{ route.public_visible ? t('public') : t('groupOnly') }}</span></div>
      <small class="table-subline gw-req-line" :class="{ 'gw-warn-text': degraded }" :title="health?.last_attempt_at ? formatFullDate(health.last_attempt_at) : ''">{{ healthSummary(route, health) }}</small>
      <small v-if="cooling" class="table-subline gw-pricing-cooldown" :title="health?.cooldown_until ? formatFullDate(health.cooldown_until) : ''">{{ cooling.reason ? t('cooldownReason', { time: cooling.until, reason: cooling.reason }) : t('cooldown', { time: cooling.until }) }}</small>
    </td>
    <td class="gw-num">{{ formatLimit(route.context_window_tokens) }}<small class="table-subline">{{ t('output', { limit: formatLimit(route.max_output_tokens) }) }}</small></td>
    <td class="gw-route-cost">
      <span :class="cost.tone">{{ cost.text }}</span>
      <div v-if="route.cost_type === 'paid'"><small v-for="(note, index) in priceNotes(route)" :key="index" class="table-subline">{{ note }}</small></div>
    </td>
    <td>
      <div class="gw-caps" role="list" :aria-label="t('capabilities')"><span v-for="(tile, index) in capabilities" :key="index" class="gw-cap" :class="`gw-cap--${tile.value}`" :title="tile.title" :aria-label="tile.title" role="listitem">{{ tile.glyph }}</span></div>
    </td>
    <td class="align-right gw-actions">
      <a class="text-button" :href="`#/playground?route=${route.id}`">{{ t('test') }}</a>
      <a v-if="supportsImageOutput(route)" class="text-button" :href="`#/playground?route=${route.id}&output=image`">{{ t('generate') }}</a>
      <button class="text-button" type="button" :disabled="locked" @click="emit('edit')">{{ t('edit') }}</button>
      <button class="text-button text-button--danger" type="button" :disabled="locked || busy" @click="emit('remove')">{{ t('delete') }}</button>
    </td>
  </tr>
</template>
