import { localizedError } from '../../i18n/core.ts'
import { playgroundText as t } from '../../i18n/messages/playground.ts'
import type { PlaygroundAPI } from './request.ts'

export interface Attachment {
  file: File
  format: string
  mime: string
  data: string | null // base64, null until the file has been read
}

const imageTypes: Record<string, string> = { png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', gif: 'image/gif', webp: 'image/webp' }
export const chatAudioLimitMiB = 12
const chatAudioTypes: Record<string, string> = { wav: 'audio/wav', mp3: 'audio/mpeg' }
const transcriptionTypes: Record<string, string> = {
  ...chatAudioTypes, m4a: 'audio/mp4', mp4: 'audio/mp4', mpeg: 'audio/mpeg', mpga: 'audio/mpeg', webm: 'audio/webm', ogg: 'audio/ogg', flac: 'audio/flac',
}

// Checks a chosen file by its extension and size. The gateway checks the content.
export function openAttachment(kind: 'image' | 'audio', file: File, api: PlaygroundAPI): Attachment {
  const transcribing = api === 'transcriptions'
  const [types, limit, formats] = kind === 'image'
    ? [imageTypes, 5, 'imageOnly'] as const
    : transcribing ? [transcriptionTypes, 16, 'transcriptionOnly'] as const : [chatAudioTypes, chatAudioLimitMiB, 'audioOnly'] as const
  const format = file.name.toLowerCase().split('.').pop() ?? ''
  if (!Object.hasOwn(types, format)) throw localizedError(() => t(formats))
  if (file.size > limit * 1024 * 1024) throw localizedError(() => t(kind === 'image' ? 'imageLimit' : 'audioLimit', { limit }))
  return { file, format, mime: types[format], data: null }
}

export function encodeBase64(buffer: ArrayBuffer): string {
  const bytes = new Uint8Array(buffer)
  const chunk = 0x8000 // fromCharCode takes a limited number of arguments
  let binary = ''
  for (let offset = 0; offset < bytes.length; offset += chunk) binary += String.fromCharCode(...bytes.subarray(offset, offset + chunk))
  return btoa(binary)
}

export const dataURL = (attachment: Attachment | null) => (attachment && attachment.data !== null ? `data:${attachment.mime};base64,${attachment.data}` : '')
