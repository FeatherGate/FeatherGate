import { ref } from 'vue'

export type Language = 'zh-CN' | 'en'
const preferenceKey = 'gateway.console.language'

export function readPreference(key: string): string | null {
  try { return window.localStorage.getItem(key) } catch { return null }
}

export const storageUnavailable = ref(false)

// Storage may be disabled in a private browsing context. The live session still works.
export function trySavePreference(key: string, value: string): boolean {
  try {
    window.localStorage.setItem(key, value)
    return true
  } catch {
    return false
  }
}

export function savePreference(key: string, value: string) {
  if (!trySavePreference(key, value)) storageUnavailable.value = true
}

export const language = ref<Language>(readPreference(preferenceKey) === 'en' ? 'en' : 'zh-CN')

export function setLanguage(value: Language) {
  language.value = value
  savePreference(preferenceKey, value)
}

// Store only the local rendering callback when an error becomes a lasting
// notice. Callers must capture display scalars, never raw HTTP bodies.
const errorText = new WeakMap<Error, () => string>()
export function localizedError(render: () => string, error = new Error()): Error {
  errorText.set(error, render)
  return Object.defineProperty(error, 'message', { get: render })
}

export const errorRenderer = (error: Error) => errorText.get(error)

type Pair = readonly [chinese: string, english: string]
type Catalog = Record<string, Pair>
type Fields<S extends string> = S extends `${string}{${infer Name}}${infer Tail}` ? Name | Fields<Tail> : never
type Args<S extends string> = [Fields<S>] extends [never] ? [] : [values: Record<Fields<S>, unknown>]

// Read the ref at render time, including when called by computed labels.
// Only catalog placeholders are interpolated. Substitution text is never
// parsed as another message or executed as markup.
export function defineMessages<const C extends Catalog>(catalog: C) {
  function translate<K extends keyof C & string>(key: K, ...args: Args<C[K][number]>): string {
    const message = catalog[key][language.value === 'en' ? 1 : 0]
    const values: Record<string, unknown> | undefined = args[0]
    if (!values) return message
    return message.replace(/\{(\w+)\}/g, (_, name: string) => String(values[name] ?? ''))
  }
  return Object.assign(translate, { catalog })
}
