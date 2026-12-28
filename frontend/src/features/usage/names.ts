import type { Filters } from './types.ts'

// Only route/provider can lack a recorded name. The wire format with
// distinct_names=true reserves __none__ for that case and escapes a real
// name matching ~*__none__ with one extra tilde. See docs/usage-api.md.
export const NONE = '__none__'

export function reservedName(value = '') {
  return /^~*__none__$/.test(value)
}

// A legacy __none__ filter included the literal name as well as missing
// values. Keep that query intact until its last ambiguous filter is gone.
// Then migrate any remaining literal ~__none__ names exactly once.
export function upgradeLegacyNames(filters: Filters) {
  if (filters.route === NONE || filters.provider === NONE) return { filters, legacyNames: true }
  const next = { ...filters }
  for (const field of ['route', 'provider'] as const) {
    const value = next[field]
    if (value && reservedName(value)) next[field] = '~' + value
  }
  return { filters: next, legacyNames: false }
}

export function nameLabel(value: string, distinct: boolean) {
  return distinct && value !== NONE && reservedName(value) ? value.slice(1) : value
}
