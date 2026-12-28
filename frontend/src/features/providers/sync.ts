import type { Provider } from '../../types.ts'

export function syncError(provider: Provider): string {
  return provider.last_sync_error?.trim() ?? ''
}

export function shortened(text: string, limit = 160): string {
  const characters = [...text]
  return characters.length > limit ? `${characters.slice(0, limit - 1).join('')}…` : text
}
