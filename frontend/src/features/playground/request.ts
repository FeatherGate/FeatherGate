import { localizedError } from '../../i18n/core.ts'
import { playgroundText as t } from '../../i18n/messages/playground.ts'
import { applyPlaygroundOutput, type PlaygroundOutputMode } from '../../playground.ts'
import type { ReasoningEffort } from '../../types.ts'

export const playgroundAPIs = ['chat', 'responses', 'transcriptions', 'decisions'] as const
export type PlaygroundAPI = typeof playgroundAPIs[number]

export function playgroundAPILabel(api: PlaygroundAPI): string {
  switch (api) {
    case 'chat': return 'Chat Completions'
    case 'responses': return 'Responses'
    case 'transcriptions': return t('transcriptions')
    case 'decisions': return 'Decisions'
  }
}

export type PlaygroundRequest = Record<string, unknown>

export function createPrompt() {
  return {
    api: 'chat' as PlaygroundAPI, system: 'You are a helpful assistant.', user: '', history_json: '',
    // Empty numbers are not sent, so the upstream uses its own default.
    temperature: '' as string | number, top_p: '' as string | number, max_tokens: '' as string | number,
    reasoning: 'default' as ReasoningEffort | 'default', stream: true, include_usage: true, tools_json: '', tool_choice: '', advanced_json: '',
    summary: 'default', verbosity: 'default', store: false, previous_response_id: '',
    language: '', response_format: 'json', questions_json: '',
    aspect_ratio: '', image_size: '',
  }
}
export type Prompt = ReturnType<typeof createPrompt>

export interface AudioInput { data: string; format: string; filename: string; mime: string }
export interface PlaygroundInput {
  model: string | undefined
  image: string // data URL, or empty
  audio: AudioInput | null
}

// Chat and Responses share the text controls; the other two have a few fields of their own.
export const isConversation = (api: PlaygroundAPI) => api === 'chat' || api === 'responses'

const isSet = (value: string | number) => String(value).trim() !== ''
const object = (value: unknown): PlaygroundRequest => (value && typeof value === 'object' && !Array.isArray(value) ? { ...value } : {})

function parseJSON(text: string, field: 'historyJSON' | 'advancedJSON' | 'questionsJSON' | 'Tools JSON'): unknown {
  if (!text.trim()) return undefined
  try { return JSON.parse(text) } catch { throw localizedError(() => t('invalidJSON', { field: field === 'Tools JSON' ? field : t(field) })) }
}

export function parseHistory(text: string): unknown[] {
  const history = parseJSON(text, 'historyJSON')
  if (history === undefined) return []
  if (!Array.isArray(history)) throw localizedError(() => t('invalidHistory'))
  return history
}

function transcription(prompt: Prompt, { model, audio }: PlaygroundInput): PlaygroundRequest {
  if (!audio) throw localizedError(() => t('audioRequired'))
  const request = { ...object(parseJSON(prompt.advanced_json, 'advancedJSON')), model, response_format: prompt.response_format } as PlaygroundRequest
  delete request.stream
  if (prompt.user.trim()) request.prompt = prompt.user
  if (prompt.language.trim()) request.language = prompt.language.trim()
  request.file = { data: audio.data, filename: audio.filename, content_type: audio.mime }
  return request
}

function decisions(prompt: Prompt, { model, image }: PlaygroundInput): PlaygroundRequest {
  if (!prompt.user.trim() && !image) throw localizedError(() => t('decisionsRequired'))
  if (!prompt.questions_json.trim()) throw localizedError(() => t('invalidJSON', { field: t('questionsJSON') }))
  const questions = parseJSON(prompt.questions_json, 'questionsJSON')
  if (!Array.isArray(questions) || !questions.length) throw localizedError(() => t('questionsRequired'))
  const request = { ...object(parseJSON(prompt.advanced_json, 'advancedJSON')), model, questions } as PlaygroundRequest
  delete request.stream
  request.input = image ? [{ role: 'user', content: [...inputText(prompt), { type: 'input_image', image_url: image }] }] : prompt.user
  return request
}

const inputText = (prompt: Prompt) => (prompt.user ? [{ type: 'input_text', text: prompt.user }] : [])
const system = (prompt: Prompt) => (prompt.system ? [{ role: 'system', content: prompt.system }] : [])

// Settings chosen on the page win over the same settings in the advanced JSON.
function conversation(prompt: Prompt, input: PlaygroundInput): PlaygroundRequest {
  const request: PlaygroundRequest = { ...object(parseJSON(prompt.advanced_json, 'advancedJSON')), model: input.model, stream: prompt.stream }
  const history = parseHistory(prompt.history_json)
  const tools = parseJSON(prompt.tools_json, 'Tools JSON')
  if (isSet(prompt.temperature)) request.temperature = Number(prompt.temperature)
  if (isSet(prompt.top_p)) request.top_p = Number(prompt.top_p)
  if (tools !== undefined) request.tools = tools
  if (prompt.tool_choice) request.tool_choice = prompt.tool_choice
  return prompt.api === 'responses' ? responses(request, history, prompt, input) : chat(request, history, prompt, input)
}

function chat(request: PlaygroundRequest, history: unknown[], prompt: Prompt, { image, audio }: PlaygroundInput): PlaygroundRequest {
  const content = image || audio ? [
    ...(prompt.user ? [{ type: 'text', text: prompt.user }] : []),
    ...(image ? [{ type: 'image_url', image_url: { url: image, detail: 'auto' } }] : []),
    ...(audio ? [{ type: 'input_audio', input_audio: { data: audio.data, format: audio.format } }] : []),
  ] : prompt.user
  request.messages = [...system(prompt), ...history, { role: 'user', content }]
  setOrDelete(request, 'max_tokens', isSet(prompt.max_tokens) ? Number(prompt.max_tokens) : undefined)
  if (prompt.reasoning !== 'default') request.reasoning_effort = prompt.reasoning
  if (prompt.stream && prompt.include_usage) request.stream_options = { ...request.stream_options as object, include_usage: true }
  else if (prompt.stream && request.stream_options) {
    // Anything else in the advanced JSON is sent as written, also when it is no object.
    const options = request.stream_options as PlaygroundRequest
    delete options.include_usage
    if (!Object.keys(options).length) delete request.stream_options
  }
  return request
}

function responses(request: PlaygroundRequest, history: unknown[], prompt: Prompt, { image }: PlaygroundInput): PlaygroundRequest {
  // The chosen API owns the envelope: drop what belongs to Chat Completions.
  for (const key of ['messages', 'max_tokens', 'reasoning_effort', 'stream_options']) delete request[key]
  request.input = [...history, { role: 'user', content: [...inputText(prompt), ...(image ? [{ type: 'input_image', image_url: image }] : [])] }]
  request.store = prompt.store
  setOrDelete(request, 'instructions', prompt.system || undefined)
  setOrDelete(request, 'max_output_tokens', isSet(prompt.max_tokens) ? Number(prompt.max_tokens) : undefined)
  setOrDelete(request, 'previous_response_id', prompt.previous_response_id.trim() || undefined)
  const reasoning = object(request.reasoning)
  if (prompt.reasoning !== 'default') reasoning.effort = prompt.reasoning
  if (prompt.summary !== 'default') reasoning.summary = prompt.summary
  if (Object.keys(reasoning).length) request.reasoning = reasoning
  const text = object(request.text)
  if (prompt.verbosity !== 'default') text.verbosity = prompt.verbosity
  if (Object.keys(text).length) request.text = text
  return request
}

function setOrDelete(target: PlaygroundRequest, key: string, value: unknown) {
  if (value === undefined) delete target[key]
  else target[key] = value
}

// Build the request as a client of the selected public API would send it.
export function buildRequest(output: PlaygroundOutputMode, prompt: Prompt, input: PlaygroundInput): PlaygroundRequest {
  if (output === 'image') {
    const request = { ...object(parseJSON(prompt.advanced_json, 'advancedJSON')), model: input.model, messages: [...system(prompt), { role: 'user', content: prompt.user }] }
    return applyPlaygroundOutput(request, output, { aspectRatio: prompt.aspect_ratio, imageSize: prompt.image_size })
  }
  if (prompt.api === 'transcriptions') return applyPlaygroundOutput(transcription(prompt, input), output)
  if (prompt.api === 'decisions') return applyPlaygroundOutput(decisions(prompt, input), output)
  if (prompt.api === 'responses' && !prompt.user.trim() && !input.image) throw localizedError(() => t('textOrImage'))
  if (prompt.api === 'chat') {
    if (!prompt.user.trim() && !input.image && !input.audio) throw localizedError(() => t('textImageAudio'))
    // The file may have been chosen for a transcription.
    if (input.audio && input.audio.format !== 'wav' && input.audio.format !== 'mp3') throw localizedError(() => t('chatAudioRequired'))
  }
  return applyPlaygroundOutput(conversation(prompt, input), output)
}
