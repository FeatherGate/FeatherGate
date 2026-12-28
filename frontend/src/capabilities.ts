import type { Capability, CapabilityKey } from './types'

export const textConversationKeys = ['chat', 'input_text', 'output_text'] as const satisfies readonly CapabilityKey[]
export type TextConversationKey = typeof textConversationKeys[number]

export const independentCapabilityKeys = ['streaming', 'tools', 'reasoning', 'input_image', 'input_audio', 'output_image'] as const satisfies readonly CapabilityKey[]

export function textConversationCapability(values?: Partial<Record<CapabilityKey, Capability>> | null): Capability {
  const states = textConversationKeys.map((key) => values?.[key] ?? 'unknown')
  if (states.every((state) => state === 'supported')) return 'supported'
  if (states.some((state) => state === 'unsupported')) return 'unsupported'
  return 'unknown'
}

export function textConversationSource(values?: Partial<Record<CapabilityKey, string>> | null) {
  const sources = new Set(textConversationKeys.map((key) => values?.[key] ?? 'unknown'))
  return sources.size === 1 ? [...sources][0] : 'mixed'
}
