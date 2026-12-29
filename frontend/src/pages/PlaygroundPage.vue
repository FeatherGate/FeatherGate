<script setup lang="ts">
import { playgroundText as t } from '../i18n/messages/playground.ts'
import { computed, onActivated, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch, type ShallowRef } from 'vue'
import { localizedError } from '../i18n/core.ts'
import { api, jsonBody } from '../api.ts'
import { useKeyDestination } from '../useKeyDestination.ts'
import FormField from '../components/FormField.vue'
import SettingHelp from '../components/SettingHelp.vue'
import PageHeader from '../components/PageHeader.vue'
import ApiParameters from '../features/playground/ApiParameters.vue'
import { chatAudioLimitMiB, dataURL, encodeBase64, openAttachment, type Attachment } from '../features/playground/attachment.ts'
import AttachmentInput from '../features/playground/AttachmentInput.vue'
import PlaygroundOutput from '../features/playground/PlaygroundOutput.vue'
import { buildRequest, createPrompt, isConversation, parseHistory, playgroundAPILabel, playgroundAPIs, type PlaygroundAPI } from '../features/playground/request.ts'
import { appendTurn, playgroundResult, type PlaygroundResult } from '../features/playground/result.ts'
import { readPlaygroundResult } from '../features/playground/stream.ts'
import { attachmentSupport, chatOnlyRestriction, type Target } from '../features/playground/support.ts'
import { errorMessage, unwrapItems } from '../format.ts'
import { normalizeModelGroups, normalizeRoutes } from '../normalize.ts'
import { createPlaygroundImageStore, imageAspectRatios, imageOutputGroups, imageSizes, supportsImageOutput, type PlaygroundOutputMode } from '../playground.ts'
import { effectiveReasoningEfforts, reasoningEfforts } from '../reasoning.ts'
import type { ModelGroup, Protocol, Route } from '../types.ts'
import { findUpstreamPreset, upstreamPresets, type UpstreamPresetID } from '../upstreamPresets.ts'

const routes = ref<Route[]>([])
const groups = ref<ModelGroup[]>([])
const keys = ref<Array<{ id: number; name: string }>>([])
const targetsReady = ref(false)
const keysError = shallowRef<() => string>()

const outputMode = ref<PlaygroundOutputMode>('text')
const targetMode = ref<Target['mode']>('group')
const targetId = ref('')
const keyId = ref('')
const urlPreset = ref<UpstreamPresetID>('custom')
const temporary = reactive({ base_url: '', api_key: '', protocol: 'openai' as Protocol, model: '' })
const keyWarning = useKeyDestination(temporary)
const prompt = reactive(createPrompt())
const image = shallowRef<Attachment | null>(null)
const audio = shallowRef<Attachment | null>(null)

const result = shallowRef<PlaygroundResult | null>(null)
const continued = ref(false)
const loading = ref(false)
const failure = shallowRef<unknown>()
const error = computed(() => failure.value === undefined ? '' : errorMessage(failure.value))
const generatedImages = createPlaygroundImageStore()
let disposed = false
let activeRequest: AbortController | undefined

const creatingImage = computed(() => outputMode.value === 'image')
// The controls shown: image output has none of the text APIs' settings.
const mode = computed<PlaygroundAPI | 'image'>(() => (creatingImage.value ? 'image' : prompt.api))
const conversation = computed(() => mode.value !== 'image' && isConversation(mode.value))
const target = computed<Target>(() => {
  const id = Number(targetId.value)
  return {
    mode: targetMode.value, protocol: temporary.protocol,
    route: targetMode.value === 'route' ? routes.value.find((route) => route.id === id) : undefined,
    group: targetMode.value === 'group' ? groups.value.find((group) => group.id === id) : undefined,
  }
})
const targetOptions = computed(() => {
  if (targetMode.value === 'route') return routes.value.filter((route) => !creatingImage.value || supportsImageOutput(route)).map((route) => ({ value: String(route.id), label: `${route.route_alias} · ${route.provider_name}` }))
  if (targetMode.value === 'group') return (creatingImage.value ? imageOutputGroups(groups.value) : groups.value).map((group) => ({ value: String(group.id), label: group.name }))
  return []
})
const visibleEfforts = computed(() => (targetMode.value === 'route' ? effectiveReasoningEfforts(target.value.route) : reasoningEfforts))
const chatOnly = computed(() => chatOnlyRestriction(target.value))

const emptyTarget = computed(() => {
  if (!targetsReady.value || targetMode.value === 'temporary' || targetOptions.value.length) return ''
  if (creatingImage.value) return t(targetMode.value === 'group' ? 'noImageGroups' : 'noImageRoutes')
  return t(targetMode.value === 'group' ? 'noGroups' : 'noRoutes')
})
// Only wait for attachments sent by the current API. A hidden draft must not block another mode.
const reading = computed(() => (mode.value !== 'image' && mode.value !== 'transcriptions' && image.value?.data === null)
  || ((mode.value === 'chat' || mode.value === 'transcriptions') && audio.value?.data === null))
const sendLabel = computed(() => {
  if (reading.value) return t('readingFile')
  if (!loading.value) return t(creatingImage.value ? 'generate' : 'send')
  if (creatingImage.value) return t('generating')
  return t(conversation.value && prompt.stream ? 'streaming' : 'sending')
})

const userHelp = computed(() => ({
  image: t('imagePromptHelp'), chat: t('userHelp'), responses: t('userHelp'), transcriptions: t('transcriptionHelp'), decisions: t('decisionsHelp'),
}))
const userLabels = computed(() => ({
  image: t('imagePrompt'), chat: t('user'), responses: t('user'), transcriptions: t('audioPrompt'), decisions: t('decisionsPrompt'),
}))
const userPlaceholders = computed(() => ({
  image: t('imageHint'), chat: t('chatHint'), responses: t('responsesHint'), transcriptions: t('transcriptionsHint'), decisions: t('decisionsHint'),
}))
const imageBlocks = { chat: 'Chat Completions image_url', responses: 'Responses input_image', decisions: 'Decisions input_image' }

// Chat's attachment capability checks and route fallback do not describe the native APIs.
const imageSupport = computed(() => mode.value === 'chat'
  ? attachmentSupport('image', target.value)
  : { note: t(mode.value === 'responses' ? 'nativeImage' : 'decisionsImage') })
const chatAudioTooLarge = computed(() => mode.value === 'chat' && (audio.value?.file.size ?? 0) > chatAudioLimitMiB * 1024 * 1024)
const audioSupport = computed(() => {
  if (mode.value === 'transcriptions') return { note: t('transcriptionFile') }
  // A file selected on the transcription tab may still be attached when switching back to Chat.
  if (audio.value && !['wav', 'mp3'].includes(audio.value.format)) return { confirmed: false, note: t('chatAudioRequired') }
  if (chatAudioTooLarge.value) return { confirmed: false, note: t('audioLimit', { limit: chatAudioLimitMiB }) }
  return attachmentSupport('audio', target.value)
})

function applyURLPreset() {
  const preset = findUpstreamPreset(urlPreset.value)
  if (!preset) return
  temporary.base_url = preset.url
  temporary.protocol = preset.protocol
}

async function attach(slot: ShallowRef<Attachment | null>, kind: 'image' | 'audio', file: File) {
  failure.value = undefined
  let attachment: Attachment | undefined
  try {
    attachment = openAttachment(kind, file, prompt.api)
    slot.value = attachment
    const data = encodeBase64(await file.arrayBuffer())
    // The file may have been replaced or removed while it was read.
    if (!disposed && slot.value === attachment) slot.value = { ...attachment, data }
  } catch (reason) {
    if (disposed || (attachment && slot.value !== attachment)) return
    if (attachment) slot.value = null
    failure.value = reason
  }
}

// Templates unwrap refs, so the slots are bound here.
const selectImage = (file: File) => attach(image, 'image', file)
const selectAudio = (file: File) => attach(audio, 'audio', file)

async function loadKeys() {
  try {
    keys.value = unwrapItems<{ id?: unknown; name?: unknown } | null>(await api('/keys'))
      .map((key) => ({ id: Number(key?.id), name: String(key?.name ?? '') })).filter(({ id }) => Number.isSafeInteger(id) && id > 0)
    keysError.value = undefined
  } catch (reason) {
    keys.value = []
    keysError.value = () => t('keysError', { reason: errorMessage(reason) })
  }
}

async function loadTargets() {
  try {
    const [routePayload, groupPayload] = await Promise.all([api<unknown>('/routes'), api<unknown>('/model-groups'), loadKeys()])
    routes.value = normalizeRoutes(routePayload)
    groups.value = normalizeModelGroups(groupPayload)
    targetsReady.value = true
    applyHashTarget()
    ensureTarget()
  } catch (reason) {
    failure.value = reason
  }
}

function ensureTarget() {
  if (creatingImage.value && targetMode.value === 'temporary') targetMode.value = 'route'
  if (targetMode.value === 'temporary') return
  const options = targetOptions.value
  if (!options.some((option) => option.value === targetId.value)) targetId.value = options[0]?.value ?? ''
}

function applyHashTarget() {
  if (!window.location.hash.startsWith('#/playground')) return
  const params = new URLSearchParams(window.location.hash.split('?')[1] ?? '')
  const output = params.get('output')
  if (output === 'text' || output === 'image') outputMode.value = output
  for (const kind of ['route', 'group'] as const) {
    const id = params.get(kind)
    if (!id) continue
    targetMode.value = kind
    targetId.value = id
    return
  }
}

async function submit() {
  if (loading.value || disposed || reading.value) return
  loading.value = true
  failure.value = undefined
  result.value = null
  generatedImages.clear()
  const controller = activeRequest = new AbortController()
  const output = outputMode.value
  try {
    const usedAPI = output === 'image' ? 'chat' : prompt.api
    if (output === 'image') {
      if (targetMode.value === 'temporary' || !targetOptions.value.some((option) => option.value === targetId.value)) throw localizedError(() => t('imageTargetRequired'))
      if (!prompt.user.trim()) throw localizedError(() => t('imagePromptRequired'))
    }
    const { route, group } = target.value
    if (chatAudioTooLarge.value) throw localizedError(() => t('audioLimit', { limit: chatAudioLimitMiB }))
    const voice = audio.value
    const request = buildRequest(output, prompt, {
      model: targetMode.value === 'temporary' ? temporary.model : route?.route_alias ?? group?.name,
      image: dataURL(image.value),
      audio: voice && voice.data !== null ? { data: voice.data, format: voice.format, filename: voice.file.name, mime: voice.mime } : null,
    })
    const payload = await api<Record<string, unknown>>('/tools/playground', {
      method: 'POST',
      signal: controller.signal,
      body: jsonBody({
        api: usedAPI,
        key_id: output === 'text' && keyId.value ? Number(keyId.value) : undefined,
        target_type: targetMode.value,
        ...(targetMode.value === 'temporary'
          ? { base_url: temporary.base_url, api_key: temporary.api_key, protocol: temporary.protocol }
          : { target_id: Number(targetId.value) }),
        request,
      }),
    }, (response) => readPlaygroundResult(response, controller.signal))
    if (disposed) return
    result.value = playgroundResult(payload, { api: usedAPI, output, request, preview: generatedImages.replace })
    continued.value = false
  } catch (reason) {
    if (!disposed) failure.value = reason
  } finally {
    loading.value = false
    activeRequest = undefined
  }
}

function continueConversation() {
  if (!result.value) return
  try {
    prompt.history_json = appendTurn(parseHistory(prompt.history_json), result.value)
    continued.value = true
    failure.value = undefined
  } catch (reason) {
    failure.value = reason
  }
}

watch(creatingImage, (creating) => {
  if (!creating) return
  prompt.stream = false
  image.value = null
  audio.value = null
})
watch(chatOnly, (reason) => {
  if (reason && prompt.api !== 'chat') prompt.api = 'chat'
})
watch([targetMode, targetId, outputMode, visibleEfforts], () => {
  ensureTarget()
  if (prompt.reasoning !== 'default' && !visibleEfforts.value.includes(prompt.reasoning)) prompt.reasoning = 'default'
})

onMounted(() => {
  window.addEventListener('hashchange', applyHashTarget)
  void loadTargets()
})
// The page is kept alive: the form and the result stay, the choices are read again.
let shown = false
onActivated(() => {
  applyHashTarget()
  ensureTarget()
  if (shown) void loadTargets()
  shown = true
})
onBeforeUnmount(() => {
  disposed = true
  activeRequest?.abort()
  window.removeEventListener('hashchange', applyHashTarget)
  temporary.api_key = ''
  generatedImages.clear()
})
</script>

<template>
  <div>
    <PageHeader eyebrow="API Toolbox" title="Playground" :description="t('description')" />
    <div class="playground-layout">
      <section class="panel playground-form">
        <form class="form-stack editor-form" autocomplete="off" @submit.prevent="submit">
          <fieldset class="form-stack">
            <legend>{{ t('setup') }}</legend>
            <fieldset>
              <legend>{{ t('outputMode') }} <SettingHelp :label="t('outputMode')" :text="t('outputHelp')" /></legend>
              <div class="segmented segmented--two">
                <label><input v-model="outputMode" type="radio" name="gw-playground-output" value="text">{{ t('text') }}</label>
                <label><input v-model="outputMode" type="radio" name="gw-playground-output" value="image">{{ t('generate') }}</label>
              </div>
              <p v-if="creatingImage" class="field-help">{{ t('imageAccess') }}</p>
              <p v-else-if="image || audio" class="inline-warning">{{ t('clearAttachments') }}</p>
            </fieldset>
            <fieldset>
              <legend>{{ t('targetType') }} <SettingHelp :label="t('targetType')" :text="creatingImage ? t('imageHelp') : t('targetTypeHelp')" /></legend>
              <div class="segmented segmented--three">
                <label :class="{ 'segmented-disabled': creatingImage }">
                  <input v-model="targetMode" type="radio" name="gw-playground-target" value="temporary" :disabled="creatingImage">{{ t('temporary') }}
                </label>
                <label><input v-model="targetMode" type="radio" name="gw-playground-target" value="route">{{ t('route') }}</label>
                <label><input v-model="targetMode" type="radio" name="gw-playground-target" value="group">{{ t('group') }}</label>
              </div>
            </fieldset>
            <div v-if="targetMode === 'temporary'" class="temporary-box">
              <FormField :label="t('preset')" :help="t('presetHelp')" v-slot="control">
                <select v-bind="control" v-model="urlPreset" @change="applyURLPreset">
                  <option value="custom">{{ t('custom') }}</option>
                  <option v-for="preset in upstreamPresets" :key="preset.id" :value="preset.id">{{ preset.label }}</option>
                </select>
              </FormField>
              <FormField label="Base URL" :help="t('baseHelp')" v-slot="control">
                <input v-bind="control" v-model.trim="temporary.base_url" required type="url" name="playground_upstream_base_url" autocomplete="off" spellcheck="false" placeholder="https://api.example.com/v1" @input="urlPreset = 'custom'">
              </FormField>
              <FormField :label="t('protocol')" :help="t('protocolHelp')" v-slot="control">
                <select v-bind="control" v-model="temporary.protocol">
                  <option value="openai">OpenAI-compatible</option>
                  <option value="anthropic">Anthropic</option>
                  <option value="gemini">Gemini</option>
                </select>
              </FormField>
              <FormField :label="t('model')" :help="t('modelHelp')" v-slot="control">
                <input v-bind="control" v-model.trim="temporary.model" required spellcheck="false">
              </FormField>
              <FormField :label="t('temporaryKey')" :help="t('temporaryKeyHelp')" v-slot="control">
                <input v-bind="control" v-model="temporary.api_key" required type="password" name="playground_temporary_api_key" autocomplete="new-password" data-form-type="other">
              </FormField>
              <div class="privacy-note"><strong>{{ t('sessionOnly') }}</strong><span>{{ t('privacy') }}</span></div>
            </div>
            <template v-else>
              <FormField :label="t('target')" :help="t(targetMode === 'route' ? 'routeHelp' : 'groupHelp')" v-slot="control">
                <select v-bind="control" v-model="targetId" required>
                  <option value="" disabled>{{ t('select') }}</option>
                  <option v-for="option in targetOptions" :key="option.value" :value="option.value">{{ option.label }}</option>
                </select>
              </FormField>
              <p v-if="emptyTarget" class="inline-warning" role="status">{{ emptyTarget }}</p>
            </template>
            <template v-if="!creatingImage">
              <fieldset role="radiogroup" aria-label="API">
                <legend>API <SettingHelp label="API" :text="t('apiHelp')" /></legend>
                <div class="segmented segmented--four">
                  <label v-for="value in playgroundAPIs" :key="value" :class="{ 'segmented-disabled': value !== 'chat' && chatOnly }">
                    <input v-model="prompt.api" type="radio" name="gw-playground-api" :value="value" :disabled="value !== 'chat' && Boolean(chatOnly)">{{ playgroundAPILabel(value) }}
                  </label>
                </div>
                <p v-if="chatOnly && (targetMode === 'temporary' || target.route)" class="inline-warning" role="status">{{ t(chatOnly) }}</p>
              </fieldset>
              <FormField :label="t('testAsKey')" :help="t('keyHelp')" v-slot="control">
                <select v-bind="control" v-model="keyId">
                  <option value="">{{ t('asAdmin') }}</option>
                  <option v-for="key in keys" :key="key.id" :value="String(key.id)">{{ key.name }}</option>
                </select>
              </FormField>
              <p v-if="keysError" class="inline-warning" role="status">{{ keysError() }}</p>
              <p v-if="keyId && !keys.some(key => String(key.id) === keyId)" class="inline-warning" role="status">{{ t('staleKey') }}</p>
            </template>
          </fieldset>

          <fieldset class="form-stack">
            <legend>{{ t('inputSection') }}</legend>
            <FormField :label="userLabels[mode]" :help="userHelp[mode]" v-slot="control">
              <textarea v-bind="control" v-model="prompt.user" :rows="mode === 'transcriptions' ? 2 : 4" :placeholder="userPlaceholders[mode]" />
            </FormField>
            <AttachmentInput v-if="mode !== 'image' && mode !== 'transcriptions'" :label="t('imageInput')"
              :help="t('imageFormats') + '\n' + t('imageInputHelp', { block: imageBlocks[mode] })"
              accept=".png,.jpg,.jpeg,.gif,.webp,image/png,image/jpeg,image/gif,image/webp"
              :remove-label="t('removeImage')" :attachment="image" :support="imageSupport"
              @select="selectImage($event)" @remove="image = null">
              <img :src="dataURL(image)" :alt="t('imagePreview')">
            </AttachmentInput>
            <AttachmentInput v-if="mode === 'chat' || mode === 'transcriptions'" :label="t(mode === 'transcriptions' ? 'audioFile' : 'audioInput')"
              :help="mode === 'transcriptions' ? t('transcriptionFormats') + '\n' + t('transcriptionHint') : t('chatAudioFormats') + '\n' + t('audioProtocol')"
              :accept="mode === 'transcriptions' ? '.wav,.mp3,.m4a,.mp4,.mpeg,.mpga,.webm,.ogg,.flac,audio/*' : '.wav,.mp3,audio/wav,audio/mpeg'"
              :remove-label="t('removeAudio')" :attachment="audio" :support="audioSupport"
              @select="selectAudio($event)" @remove="audio = null">
              <audio :src="dataURL(audio)" controls preload="metadata" />
            </AttachmentInput>
            <FormField v-if="creatingImage || conversation" :label="t('system')" :help="t('systemHelp')" v-slot="control">
              <textarea v-bind="control" v-model="prompt.system" rows="2" />
            </FormField>
            <FormField v-if="conversation" :label="t('historyOptional')" :help="t('historyHelp')" v-slot="control">
              <textarea v-bind="control" v-model="prompt.history_json" rows="2" spellcheck="false" placeholder="[]" />
            </FormField>
            <ApiParameters v-if="mode === 'decisions' || mode === 'transcriptions'" :prompt="prompt" />
          </fieldset>

          <fieldset v-if="creatingImage" class="form-stack">
            <legend>{{ t('imageOptions') }}</legend>
            <div class="form-grid">
              <FormField :label="t('aspectRatio')" :help="t('ratioHelp')" v-slot="control">
                <select v-bind="control" v-model="prompt.aspect_ratio">
                  <option value="">{{ t('default') }}</option>
                  <option v-for="ratio in imageAspectRatios" :key="ratio" :value="ratio">{{ ratio }}</option>
                </select>
              </FormField>
              <FormField :label="t('imageSize')" :help="t('sizeHelp')" v-slot="control">
                <select v-bind="control" v-model="prompt.image_size">
                  <option value="">{{ t('default') }}</option>
                  <option v-for="size in imageSizes" :key="size" :value="size">{{ size }}</option>
                </select>
              </FormField>
            </div>
          </fieldset>
          <fieldset v-else-if="conversation" class="form-stack">
            <legend>{{ t('settings') }} <SettingHelp :label="t('settings')" :text="t('parametersHint')" /></legend>
            <div class="form-grid sampling">
              <FormField label="Temperature" :help="t('temperatureHelp')" v-slot="control">
                <input v-bind="control" v-model="prompt.temperature" type="number" min="0" max="2" step="0.1" :placeholder="t('default')">
              </FormField>
              <FormField label="Top P" :help="t('topPHelp')" v-slot="control">
                <input v-bind="control" v-model="prompt.top_p" type="number" min="0" max="1" step="0.05" :placeholder="t('default')">
              </FormField>
              <FormField label="Max Tokens" :help="t('tokensHelp')" v-slot="control">
                <input v-bind="control" v-model="prompt.max_tokens" type="number" min="1" :placeholder="t('default')">
              </FormField>
              <FormField :label="t('reasoning')" :help="t('reasoningHint')" v-slot="control">
                <select v-bind="control" v-model="prompt.reasoning">
                  <option value="default">{{ t('defaultOption') }}</option>
                  <option v-for="effort in visibleEfforts" :key="effort" :value="effort">{{ effort === 'none' ? t('reasoningOff') : effort }}</option>
                </select>
              </FormField>
            </div>
            <FormField toggle :label="t('upstreamSSE')" :help="t('streamHint')" v-slot="control">
              <input v-bind="control" v-model="prompt.stream" type="checkbox">
            </FormField>
            <ApiParameters :prompt="prompt" />
          </fieldset>

          <details class="advanced-fields">
            <summary>{{ conversation ? t('toolsAndAdvanced') : t('advanced') }}</summary>
            <div class="form-stack">
              <template v-if="conversation">
                <FormField label="Tools JSON" :help="t('toolsHelp')" v-slot="control">
                  <textarea v-bind="control" v-model="prompt.tools_json" rows="5" spellcheck="false" :placeholder="mode === 'responses' ? '[{&quot;type&quot;:&quot;function&quot;,&quot;name&quot;:&quot;weather&quot;,&quot;parameters&quot;:{}}]' : '[{&quot;type&quot;:&quot;function&quot;,&quot;function&quot;:{&quot;name&quot;:&quot;weather&quot;,&quot;parameters&quot;:{}}}]'" />
                </FormField>
                <FormField :label="t('toolChoice')" :help="t('choiceHelp')" v-slot="control">
                  <input v-bind="control" v-model="prompt.tool_choice" spellcheck="false" placeholder="auto / required">
                </FormField>
              </template>
              <FormField :label="t('advancedJSON')" :help="t(creatingImage ? 'advancedImageHint' : mode === 'transcriptions' ? 'multipart' : 'advancedHint')" v-slot="control">
                <textarea v-bind="control" v-model="prompt.advanced_json" rows="5" spellcheck="false" placeholder='{"seed": 42}' />
              </FormField>
            </div>
          </details>
          <div class="playground-send">
            <p v-if="targetMode === 'temporary' && keyWarning" class="inline-warning" role="status">{{ keyWarning }}</p>
            <p v-if="error" class="form-error" role="alert">{{ error }}</p>
            <button class="button button--primary button--block" type="submit" :disabled="loading || reading || (creatingImage && !targetOptions.length)">{{ sendLabel }}</button>
          </div>
        </form>
      </section>
      <PlaygroundOutput :result="result" :api="prompt.api" :continued="continued" @continue="continueConversation" />
    </div>
  </div>
</template>

<style scoped>
.playground-form { min-width: 0; }
.playground-send {
  position: sticky;
  bottom: 0;
  padding-block: 12px;
  margin-bottom: -12px;
  background: var(--paper);
  border-top: 1px solid var(--line);
  z-index: 2;
}
.playground-send p { margin: 0 0 8px; max-height: 14dvh; overflow: auto; overflow-wrap: anywhere; }
.playground-send .button { min-height: 39px; font-size: 14px; }
.playground-form :deep(:is(input, textarea, button, select, summary)) { scroll-margin-block: 80px; }
@media (max-height: 570px) {
  .playground-send { position: static; }
}
.playground-form .form-stack, .temporary-box { grid-template-columns: minmax(0, 1fr); }
.playground-form fieldset.form-stack { gap: 12px; }
.playground-form fieldset fieldset > legend { font-size: 13.5px; margin-bottom: 6px; }
.playground-form .segmented { display: grid; grid-auto-columns: minmax(0, 1fr); }
.playground-form .segmented label { min-width: 0; min-height: 36px; padding-inline: 6px; line-height: 1.25; text-align: center; white-space: normal; overflow-wrap: anywhere; }
.playground-form .segmented label:has(:focus-visible) { outline: 2px solid var(--accent-dark); outline-offset: -2px; }
.playground-form .segmented--three { grid-template-columns: repeat(3, minmax(0, 1fr)); }
.playground-form .segmented--three label:not(:last-child) { border-right: 1px solid var(--line); border-bottom: 0; }
.playground-form .segmented--four { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.segmented--four label:nth-child(2) { border-right: 0; }
.segmented--four label:nth-child(-n + 2) { border-bottom: 1px solid var(--line); }
.segmented + p { margin: 8px 0 0; }
.playground-form textarea[rows="2"] { min-height: 58px; }
.advanced-fields .form-stack { padding: 12px; }
.advanced-fields :deep(label) { margin: 0; }
@media (min-width: 390px) {
  .sampling { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (max-width: 390px) {
  .playground-form { padding: 14px; }
}
</style>
