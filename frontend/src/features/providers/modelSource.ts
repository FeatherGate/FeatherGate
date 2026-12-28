import { providerText as t } from '../../i18n/messages/providers.ts'
import type { DiscoveredModel } from '../../types.ts'

interface Profile { source?: string; url?: unknown; fetched_at?: unknown; stale?: boolean }

const officialPage = (value: unknown): string => {
  if (typeof value !== 'string') return ''
  let url
  try { url = new URL(value) } catch { return '' }
  return url.origin === 'https://developers.openai.com' && !url.username && !url.password && url.pathname.startsWith('/api/docs/models') ? url.href : ''
}

// Where the capabilities and limits of a discovered model come from.
export function modelSource(model: DiscoveredModel): { label: string; url: string; fetched: string } {
  const profile = model.metadata?.gateway_documented_profile as Profile | null | undefined
  const status = model.metadata?.gateway_documentation_status as Profile | null | undefined
  let label = model.source === 'manual' ? t('manual') : t('catalog')
  if (profile?.source === 'official_documentation') label = profile.stale ? t('cachedDocs') : t('syncedDocs')
  else if (status) label = t('missingSpecs')
  return { label, url: officialPage(profile?.url ?? status?.url), fetched: typeof profile?.fetched_at === 'string' ? profile.fetched_at : '' }
}
