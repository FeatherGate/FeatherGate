import { playgroundText as t } from '../../i18n/messages/playground.ts'
import type { ModelGroup, Protocol, Route } from '../../types.ts'

export interface Target {
  mode: 'temporary' | 'route' | 'group'
  route?: Route
  group?: ModelGroup
  protocol: Protocol // of a temporary target
}

// Keep the API restriction independent of the display language. A watcher uses
// this code to reset the API only when the selected target requires it.
export function chatOnlyRestriction({ mode, route, protocol }: Target) {
  if (mode === 'temporary' && protocol !== 'openai') return 'chatOnlyTemporary'
  if (mode === 'route' && route?.provider_protocol !== 'openai') return 'chatOnlyRoute'
  return ''
}

// The gateway skips routes that are not known to read an attachment and answer in text.
export function attachmentSupport(kind: 'image' | 'audio', { mode, route, group, protocol }: Target): { confirmed: boolean; note: string } {
  const image = kind === 'image'
  const capability = image ? 'input_image' : 'input_audio'
  const supported = (item?: Route) => item?.capabilities[capability] === 'supported' && item.capabilities.output_text === 'supported'
  if (mode === 'temporary') {
    if (!image && protocol === 'anthropic') return { confirmed: false, note: t('anthropicAudio') }
    return { confirmed: false, note: t(image ? 'temporaryImage' : 'temporaryAudio') }
  }
  if (mode === 'group') {
    const count = group?.routes.filter(supported).length ?? 0
    return count
      ? { confirmed: true, note: t(image ? 'imageGroup' : 'audioGroup', { count }) }
      : { confirmed: false, note: t(image ? 'noImageSupport' : 'noAudioSupport') }
  }
  if (supported(route)) return { confirmed: true, note: t(image ? 'imageSupported' : 'audioSupported') }
  if (route?.capabilities[capability] === 'unsupported') return { confirmed: false, note: t(image ? 'imageUnsupported' : 'audioUnsupported') }
  if (route?.capabilities.output_text === 'unsupported') return { confirmed: false, note: t('noOutput') }
  return { confirmed: false, note: t(image ? 'imageUnverified' : 'audioUnverified') }
}
