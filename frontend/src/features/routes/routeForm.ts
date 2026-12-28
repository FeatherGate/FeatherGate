// The settings of a route, edited in Routes and filled in when Providers enables a model. A setting
// that follows the upstream is sent as null, so it keeps following later syncs.
import { routeText as t } from '../../i18n/messages/routes.ts'
import { independentCapabilityKeys, textConversationCapability, textConversationKeys } from '../../capabilities.ts'
import { reasoningEfforts } from '../../reasoning.ts'
import type { Capability, CapabilityOverrides, DiscoveredModel, ReasoningEffort, Route } from '../../types.ts'
import { defaultPrices, priceForm, pricePayload, type PriceForm } from './pricing.ts'

export type CapabilityField = typeof independentCapabilityKeys[number]
export type EffortMap = Partial<Record<ReasoningEffort, ReasoningEffort>>
// Fields whose value comes from the upstream until someone changes them.
export type InheritedField = CapabilityField | 'text_conversation' | 'context_window_tokens' | 'max_output_tokens' | 'reasoning_efforts' | 'reasoning_effort_map'

interface MetadataForm extends Record<CapabilityField, Capability> {
  text_conversation: Capability
  context_window_tokens: string | number
  max_output_tokens: string | number
  reasoning_efforts_known: boolean
  supported_reasoning_efforts: ReasoningEffort[]
  reasoning_effort_map: EffortMap
}

export interface RouteForm extends MetadataForm, PriceForm {
  route_alias: string
  enabled: boolean
  public_visible: boolean
  connect_timeout_sec: string | number
  first_token_timeout_sec: string | number
  total_timeout_sec: string | number
}

type Metadata = Pick<Route, 'context_window_tokens' | 'max_output_tokens' | 'supported_reasoning_efforts' | 'reasoning_effort_map'> & { capabilities?: Partial<Record<string, Capability>> }

const capability = (metadata: Metadata | undefined, key: CapabilityField): Capability => metadata?.capabilities?.[key] ?? 'unknown'

export function metadataForm(metadata: Metadata | undefined): MetadataForm {
  const efforts = metadata?.supported_reasoning_efforts
  return {
    ...Object.fromEntries(independentCapabilityKeys.map((key) => [key, capability(metadata, key)])) as Record<CapabilityField, Capability>,
    text_conversation: textConversationCapability(metadata?.capabilities),
    context_window_tokens: metadata?.context_window_tokens ?? '',
    max_output_tokens: metadata?.max_output_tokens ?? '',
    reasoning_efforts_known: Array.isArray(efforts),
    supported_reasoning_efforts: [...efforts ?? []],
    reasoning_effort_map: Object.fromEntries((efforts ?? []).map((effort) => [effort, metadata?.reasoning_effort_map?.[effort] ?? effort])),
  }
}

export function routeForm(route: Route): RouteForm {
  return {
    ...metadataForm(route), ...priceForm(route),
    route_alias: route.route_alias, enabled: route.enabled, public_visible: route.public_visible,
    connect_timeout_sec: route.connect_timeout_sec ?? '', first_token_timeout_sec: route.first_token_timeout_sec ?? '', total_timeout_sec: route.total_timeout_sec ?? '',
  }
}

// An upstream may list levels that have no checkbox here, such as `default`. A new route leaves them out.
const offeredEfforts = (model: DiscoveredModel) => model.supported_reasoning_efforts?.filter((effort) => reasoningEfforts.includes(effort))
export const discoveredForm = (model: DiscoveredModel) => metadataForm({ ...model, supported_reasoning_efforts: offeredEfforts(model) })

export function newRouteForm(model: DiscoveredModel): RouteForm {
  return {
    ...discoveredForm(model), ...defaultPrices(model),
    route_alias: model.upstream_model, enabled: true, public_visible: false, connect_timeout_sec: '', first_token_timeout_sec: '', total_timeout_sec: '',
  }
}

function tokenLimit(value: string | number): number | null {
  if (value === '') return null
  const parsed = Number(value)
  if (!Number.isSafeInteger(parsed) || parsed <= 0) throw new Error(t('tokenError'))
  return parsed
}

const seconds = (value: string | number) => (value === '' ? null : Number(value))
const sorted = (efforts: ReasoningEffort[]) => [...efforts].sort()

function effortMap(form: RouteForm, map: EffortMap | null | undefined): EffortMap {
  return form.reasoning_efforts_known ? Object.fromEntries(form.supported_reasoning_efforts.map((effort) => [effort, map?.[effort] ?? effort])) : {}
}

function commonPayload(form: RouteForm) {
  return {
    route_alias: form.route_alias, enabled: form.enabled, public_visible: form.public_visible, ...pricePayload(form),
    connect_timeout_sec: seconds(form.connect_timeout_sec), first_token_timeout_sec: seconds(form.first_token_timeout_sec), total_timeout_sec: seconds(form.total_timeout_sec),
  }
}

// `changes` says which inherited fields were edited or reset; the others keep their stored override.
export type Changes = Partial<Record<InheritedField, 'manual' | 'upstream'>>

export function updatePayload(form: RouteForm, route: Route, changes: Changes) {
  const choose = <T>(field: InheritedField, stored: T | null | undefined, manual: () => T | null): T | null => {
    if (!changes[field]) return stored ?? null
    return changes[field] === 'manual' ? manual() : null
  }
  const sources = route.metadata_sources
  const overrides = route.capability_overrides
  return {
    provider_model_id: route.provider_model_id, ...commonPayload(form),
    capability_overrides: {
      ...Object.fromEntries(independentCapabilityKeys.map((key) => [key, choose(key, overrides?.[key], () => form[key])])),
      ...Object.fromEntries(textConversationKeys.map((key) => [key, choose('text_conversation', overrides?.[key], () => form.text_conversation)])),
    } as CapabilityOverrides,
    context_window_tokens: choose('context_window_tokens', sources?.context_window === 'manual' ? route.context_window_tokens : null, () => tokenLimit(form.context_window_tokens)),
    max_output_tokens: choose('max_output_tokens', sources?.max_output === 'manual' ? route.max_output_tokens : null, () => tokenLimit(form.max_output_tokens)),
    supported_reasoning_efforts: choose('reasoning_efforts', sources?.reasoning_efforts === 'manual' ? route.supported_reasoning_efforts : null,
      () => (form.reasoning_efforts_known ? sorted(form.supported_reasoning_efforts) : null)),
    reasoning_effort_map: choose('reasoning_effort_map', sources?.reasoning_effort_map === 'manual' ? route.reasoning_effort_map ?? {} : null,
      () => (form.reasoning_efforts_known ? effortMap(form, form.reasoning_effort_map) : null)),
  }
}

// What a dialog holds, to tell whether it was changed: the fields it shows, without what a hidden one
// still remembers, and what would be saved, since an override may equal the inherited value.
export function editedState(form: RouteForm, payload: () => unknown) {
  const shown = {
    ...form,
    // The chosen levels stay visible and editable while the list itself is switched off.
    reasoning_effort_map: Object.fromEntries(form.supported_reasoning_efforts.map((effort) => [effort, form.reasoning_effort_map[effort]])),
    ...(form.cost_type === 'paid' ? {} : { input_price: '', output_price: '', extended_pricing: {} }),
  }
  let saved
  try { saved = payload() } catch { /* invalid input differs in `shown` */ }
  return [shown, saved]
}

// A new route stores only what differs from the discovered model.
export function createPayload(form: RouteForm, model: DiscoveredModel, textConversationEdited: boolean) {
  const unlessEqual = <T>(value: T | null, detected: T | null | undefined) => (JSON.stringify(value) === JSON.stringify(detected ?? null) ? null : value)
  const map = effortMap(form, form.reasoning_effort_map)
  const efforts = offeredEfforts(model)
  return {
    provider_model_id: model.id, ...commonPayload(form),
    capability_overrides: {
      ...Object.fromEntries(independentCapabilityKeys.map((key) => [key, unlessEqual(form[key], capability(model, key))])),
      ...Object.fromEntries(textConversationKeys.map((key) => [key, textConversationEdited ? form.text_conversation : null])),
    } as CapabilityOverrides,
    context_window_tokens: unlessEqual(tokenLimit(form.context_window_tokens), model.context_window_tokens),
    max_output_tokens: unlessEqual(tokenLimit(form.max_output_tokens), model.max_output_tokens),
    supported_reasoning_efforts: unlessEqual(form.reasoning_efforts_known ? sorted(form.supported_reasoning_efforts) : null, efforts && sorted(efforts)),
    reasoning_effort_map: unlessEqual(map, effortMap(form, model.reasoning_effort_map)),
  }
}
