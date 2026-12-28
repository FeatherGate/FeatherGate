import { localizedError } from './i18n/core.ts'
import { errorsText as t } from './i18n/messages/errors.ts'

// Omitting the header opts legacy clients out of the check. Never do that for a confirmed write.
export function revisionHeaders(revision: string | undefined, resource: string, action: 'delete' | 'rotate' = 'delete') {
  if (typeof revision !== 'string' || !revision.trim()) throw localizedError(() => t('missingVersion', { resource, action: t(action) }))
  return { 'X-Config-Revision': revision }
}
