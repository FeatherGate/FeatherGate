// Report side panels distinguish a successful empty list from a failed GET
// that returned an HTML page or an unrelated JSON object. Keep accepting bare
// arrays and Go's null slice representation inside the response envelope.
export function reportRows(payload: unknown, field = 'items'): Record<string, unknown>[] {
  const value = field === 'items' && Array.isArray(payload) ? payload
    : (payload as Record<string, unknown> | null)?.[field]
  if (value === null) return []
  if (!Array.isArray(value) || value.some(row => !row || typeof row !== 'object' || Array.isArray(row))) {
    throw new TypeError('Invalid list response')
  }
  return value
}
