import type { Capability, CapabilityKey, CapabilityOverrides, CapabilitySet, CostType, ModelGroup, Protocol, Provider, Route } from './types'
import { unwrapItems } from './format'

type UnknownRecord = Record<string, unknown>

const capabilities = new Set<Capability>(['supported', 'unsupported', 'unknown'])
const costTypes = new Set<CostType>(['free', 'paid', 'unknown'])
const protocols = new Set<Protocol>(['openai', 'anthropic', 'gemini'])

function record(value: unknown): UnknownRecord | null {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as UnknownRecord : null
}

function capability(value: unknown): Capability {
  return capabilities.has(value as Capability) ? value as Capability : 'unknown'
}

const capabilityKeys: CapabilityKey[] = ['chat', 'streaming', 'tools', 'reasoning', 'input_text', 'input_image', 'input_audio', 'output_text', 'output_image']

function capabilitySet(value: unknown): CapabilitySet {
  const source = record(value)
  return Object.fromEntries(capabilityKeys.map((key) => [key, capability(source?.[key])])) as CapabilitySet
}

function capabilityOverrides(value: unknown): CapabilityOverrides {
  const source = record(value)
  return Object.fromEntries(capabilityKeys.map((key) => [key, source?.[key] == null ? null : capability(source[key])])) as CapabilityOverrides
}

function finiteNumber(value: unknown, fallback = 0): number {
  const number = Number(value)
  return Number.isFinite(number) ? number : fallback
}

export function normalizeRoute(value: unknown): Route | null {
  const item = record(value)
  if (!item) return null
  const upstreamDefaults = record(item.upstream_defaults)
  const availability = item.availability === 'available' || item.availability === 'unavailable'
    ? item.availability
    : undefined
  return {
    ...(item as unknown as Route),
    id: finiteNumber(item.id),
    provider_id: finiteNumber(item.provider_id),
    provider_model_id: finiteNumber(item.provider_model_id),
    provider_name: typeof item.provider_name === 'string' ? item.provider_name : '',
    provider_protocol: protocols.has(item.provider_protocol as Protocol) ? item.provider_protocol as Protocol : undefined,
    upstream_model: typeof item.upstream_model === 'string' ? item.upstream_model : '',
    route_alias: typeof item.route_alias === 'string' ? item.route_alias : '',
    enabled: Boolean(item.enabled),
    availability,
    available: typeof item.available === 'boolean' ? item.available : availability === 'available',
    public_visible: Boolean(item.public_visible),
    cost_type: costTypes.has(item.cost_type as CostType) ? item.cost_type as CostType : 'unknown',
    capabilities: capabilitySet(item.capabilities),
    capability_overrides: capabilityOverrides(item.capability_overrides),
    upstream_defaults: upstreamDefaults ? {
      ...(upstreamDefaults as Route['upstream_defaults']),
      capabilities: capabilitySet(upstreamDefaults.capabilities),
    } : undefined,
  }
}

export function normalizeRoutes(payload: unknown): Route[] {
  return unwrapItems<unknown>(payload).map(normalizeRoute).filter((item): item is Route => item !== null)
}

export function normalizeModelGroups(payload: unknown): ModelGroup[] {
  return unwrapItems<unknown>(payload).flatMap((value) => {
    const item = record(value)
    if (!item) return []
    return [{
      ...(item as unknown as ModelGroup),
      id: finiteNumber(item.id),
      name: typeof item.name === 'string' ? item.name : '',
      enabled: Boolean(item.enabled),
      public_visible: typeof item.public_visible === 'boolean' ? item.public_visible : true,
      routes: normalizeRoutes(item.routes),
    }]
  })
}

export function normalizeProviders(payload: unknown): Provider[] {
  return unwrapItems<unknown>(payload).flatMap((value) => {
    const item = record(value)
    if (!item) return []
    const status = item.status === 'ready' || item.status === 'disabled' ? item.status : 'pending_config'
    return [{
      ...(item as unknown as Provider),
      id: finiteNumber(item.id),
      name: typeof item.name === 'string' ? item.name : '',
      protocol: protocols.has(item.protocol as Protocol) ? item.protocol as Protocol : 'openai',
      base_url: typeof item.base_url === 'string' ? item.base_url : '',
      status,
      auto_sync: Boolean(item.auto_sync),
      model_owner: typeof item.model_owner === 'string' ? item.model_owner : '',
    }]
  })
}
