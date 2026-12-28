import { localizedError } from './i18n/core.ts'
import { playgroundOutputText as outputText } from './i18n/messages/playgroundOutput.ts'
import { playgroundText as t } from './i18n/messages/playground.ts'
import type { ModelGroup, Route } from './types.ts'

export type PlaygroundOutputMode = 'text' | 'image'
export type ImageMimeType = 'image/png' | 'image/jpeg' | 'image/webp' | 'image/gif'

export const imageAspectRatios = ['1:1', '2:3', '3:2', '3:4', '4:3', '4:5', '5:4', '9:16', '16:9', '21:9'] as const
export const imageSizes = ['1K', '2K', '4K'] as const
export const maxPlaygroundImages = 4
export const maxPlaygroundImageBytes = 16 * 1024 * 1024
export const maxPlaygroundTotalImageBytes = 24 * 1024 * 1024

type UnknownRecord = Record<string, unknown>

function record(value: unknown): UnknownRecord | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as UnknownRecord : undefined
}

export function supportsImageOutput(route?: Route): boolean {
  return Boolean(route?.enabled && route.available && route.provider_protocol === 'openai' && route.capabilities?.output_image === 'supported' && route.capabilities.chat !== 'unsupported' && route.capabilities.input_text !== 'unsupported')
}

export function imageOutputGroups(groups: ModelGroup[]): ModelGroup[] {
  return groups.filter((group) => group.enabled && group.routes.some(supportsImageOutput))
}

export function applyPlaygroundOutput(
  request: UnknownRecord,
  mode: PlaygroundOutputMode,
  options: { aspectRatio?: string; imageSize?: string } = {},
): UnknownRecord {
  const output = { ...request }
  // The visible output mode owns these fields even when advanced JSON has them.
  delete output.modalities
  delete output.output_modalities
  delete output.response_modalities
  delete output.image_config
  if (mode === 'text') return output

  const aspectRatio = options.aspectRatio?.trim() ?? ''
  const imageSize = options.imageSize?.trim() ?? ''
  if (aspectRatio && !imageAspectRatios.some((ratio) => ratio === aspectRatio)) throw localizedError(() => t('ratioRequired'))
  if (imageSize && !imageSizes.some((size) => size === imageSize)) throw localizedError(() => t('sizeRequired'))

  output.modalities = ['image']
  output.stream = false
  const imageConfig = { ...(record(request.image_config) ?? {}) }
  if (aspectRatio) imageConfig.aspect_ratio = aspectRatio
  if (imageSize) imageConfig.image_size = imageSize
  if (Object.keys(imageConfig).length) output.image_config = imageConfig
  return output
}

export interface PlaygroundImage {
  mime_type: ImageMimeType
  bytes: number
  blob: Blob
}

export interface PlaygroundImagePreview {
  mime_type: ImageMimeType
  bytes: number
  url: string
  filename: string
}

function matchesImageSignature(bytes: Uint8Array, mime: ImageMimeType): boolean {
  const begins = (signature: number[], offset = 0) => signature.every((byte, index) => bytes[offset + index] === byte)
  switch (mime) {
    case 'image/png': return begins([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])
    case 'image/jpeg': return begins([0xff, 0xd8, 0xff])
    case 'image/gif': return begins([0x47, 0x49, 0x46, 0x38, 0x37, 0x61]) || begins([0x47, 0x49, 0x46, 0x38, 0x39, 0x61])
    case 'image/webp': return begins([0x52, 0x49, 0x46, 0x46]) && begins([0x57, 0x45, 0x42, 0x50], 8)
  }
}

function parseImage(value: unknown): PlaygroundImage | undefined {
  const image = record(value)
  if (!image || typeof image.url !== 'string') return undefined
  const header = /^data:(image\/(?:png|jpeg|webp|gif));base64,/i.exec(image.url)
  if (!header) return undefined
  const mime = header[1].toLowerCase() as ImageMimeType
  if (image.mime_type !== undefined && image.mime_type !== mime) return undefined
  const base64 = image.url.slice(header[0].length)
  const padding = base64.endsWith('==') ? 2 : base64.endsWith('=') ? 1 : 0
  const expectedBytes = Math.floor(base64.length * 3 / 4) - padding
  if (expectedBytes <= 0 || expectedBytes > maxPlaygroundImageBytes || !/^[a-zA-Z0-9+/]+={0,2}$/.test(base64)) return undefined
  try {
    const binary = atob(base64)
    const decoded = new Uint8Array(binary.length)
    for (let index = 0; index < binary.length; index++) decoded[index] = binary.charCodeAt(index)
    if (decoded.length !== expectedBytes || !matchesImageSignature(decoded, mime)) return undefined
    // Derive the byte count from the data instead of trusting upstream metadata.
    return { mime_type: mime, bytes: decoded.length, blob: new Blob([decoded], { type: mime }) }
  } catch {
    return undefined
  }
}

export function parsePlaygroundMedia(value: unknown): { text: string; images: PlaygroundImage[]; rejectedImages: number } {
  const payload = record(value)
  const source = Array.isArray(payload?.images) ? payload.images : []
  const images: PlaygroundImage[] = []
  let rejectedImages = payload?.images != null && !Array.isArray(payload.images) ? 1 : 0
  let totalBytes = 0
  for (const item of source) {
    if (images.length >= maxPlaygroundImages) {
      rejectedImages++
      continue
    }
    const image = parseImage(item)
    if (!image || totalBytes + image.bytes > maxPlaygroundTotalImageBytes) {
      rejectedImages++
      continue
    }
    images.push(image)
    totalBytes += image.bytes
  }
  return { text: typeof payload?.text === 'string' ? payload.text : '', images, rejectedImages }
}

const imageExtensions: Record<ImageMimeType, string> = { 'image/png': 'png', 'image/jpeg': 'jpg', 'image/webp': 'webp', 'image/gif': 'gif' }

// Keep generated images in memory and revoke every URL on replacement or teardown.
export function createPlaygroundImageStore(urlAPI: Pick<typeof URL, 'createObjectURL' | 'revokeObjectURL'> = URL) {
  let urls: string[] = []
  const clear = () => {
    for (const url of urls) urlAPI.revokeObjectURL(url)
    urls = []
  }
  return {
    clear,
    replace(images: PlaygroundImage[]): PlaygroundImagePreview[] {
      clear()
      try {
        return images.map((image, index) => {
          const url = urlAPI.createObjectURL(image.blob)
          urls.push(url)
          return { mime_type: image.mime_type, bytes: image.bytes, url, filename: `playground-image-${index + 1}.${imageExtensions[image.mime_type]}` }
        })
      } catch (reason) {
        clear()
        throw reason
      }
    },
  }
}

// Strip sensitive data before storing the result. Only the replacement text is
// chosen at JSON serialization time, so an open debug view follows language changes.
const binary = { toJSON: () => outputText('mediaOmitted') }
const omitted = { toJSON: () => outputText('omitted') }
const credentials = { toJSON: () => outputText('credentialsOmitted') }

const maxDebugChars = 12_000
function debugText(value: string) {
  // Escape literal NULs before using a distinct marker for removed media.
  const redacted = value.replaceAll('\0', '\0n')
    // A second data URL can immediately follow the first in a raw stream.
    .replace(/data:[^\s,"']*;base64,[a-zA-Z0-9+/_=-]+?(?=data:|[^a-zA-Z0-9+/_=-]|$)/gi, '\0b')
    .replace(/("(?:b64_json|image_base64)"\s*:\s*")[a-zA-Z0-9+/=]+(")/g, '$1\0b$2')
    .replace(/("data"\s*:\s*")[a-zA-Z0-9+/=]{128,}(")/g, '$1\0b$2')
  if (/^[a-zA-Z0-9+/]{128,}={0,2}$/.test(redacted)) return binary
  if (redacted.length <= maxDebugChars && redacted === value) return value
  // Each escape uses two characters. Bound storage now and apply the display
  // limit again after inserting translated labels, whose lengths can vary.
  const parts = redacted.slice(0, 2 * (maxDebugChars + 1)).split('\0b').map(part => part.replaceAll('\0n', '\0'))
  return {
    toJSON() {
      const message = parts.join(outputText('mediaOmitted'))
      return message.length > maxDebugChars ? `${message.slice(0, maxDebugChars)}\n${outputText('truncated')}` : message
    },
  }
}

export function sanitizePlaygroundDebug(value: unknown): unknown {
  const visited = new WeakSet<object>()
  const visit = (item: unknown, depth: number): unknown => {
    if (typeof item === 'string') return debugText(item)
    if (item === null || typeof item !== 'object') return item
    if (depth > 12 || visited.has(item)) return omitted
    visited.add(item)
    if (Array.isArray(item)) return item.slice(0, 100).map((entry) => visit(entry, depth + 1))
    return Object.fromEntries(Object.entries(item).map(([key, entry]) => [
      key,
      /^(?:api_key|authorization|access_token|password|secret)$/i.test(key) ? credentials
        : /^(?:b64_json|image_base64)$/i.test(key) ? binary
          : key === 'data' && typeof entry === 'string' ? binary
            : visit(entry, depth + 1),
    ]))
  }
  return visit(value, 0)
}
