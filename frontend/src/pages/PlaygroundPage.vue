<script setup lang="ts">
import { playgroundText as t } from '../i18n/messages/playground.ts'
import { computed, onActivated, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch, type ShallowRef } from 'vue'
import { localizedError } from '../i18n/core.ts'
import { api, jsonBody } from '../api.ts'
import PageHeader from '../components/PageHeader.vue'
import ApiParameters from '../features/playground/ApiParameters.vue'
import { dataURL, encodeBase64, openAttachment, type Attachment } from '../features/playground/attachment.ts'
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
const keysError = shallowRef<() => string>()

const outputMode = ref<PlaygroundOutputMode>('text')
const targetMode = ref<Target['mode']>('group')
const targetId = ref('')
const keyId = ref('')
const urlPreset = ref<UpstreamPresetID>('custom')
const temporary = reactive({ base_url: '', api_key: '', protocol: 'openai' as Protocol, model: '' })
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

const userLabels = computed(() => ({
  image: t('imagePrompt'), chat: 'User Message', responses: 'User Message', transcriptions: t('audioPrompt'), decisions: t('decisionsPrompt'),
}))
const userPlaceholders = computed(() => ({
  image: t('imageHint'), chat: t('chatHint'), responses: t('responsesHint'), transcriptions: t('transcriptionsHint'), decisions: t('decisionsHint'),
}))
const imageBlocks = { chat: 'Chat Completions image_url', responses: 'Responses input_image', decisions: 'Decisions input_image' }

function applyURLPreset() {
  const preset = findUpstreamPreset(urlPreset.value)
  if (!preset) return
  temporary.base_url = preset.url
  temporary.protocol = preset.protocol
}

async function attach(slot: ShallowRef<Attachment | null>, kind: 'image' | 'audio', file: File) {
  failure.value = undefined
  try {
    const attachment = openAttachment(kind, file, prompt.api)
    slot.value = attachment
    const data = encodeBase64(await file.arrayBuffer())
    // The file may have been replaced or removed while it was read.
    if (!disposed && slot.value === attachment) slot.value = { ...attachment, data }
  } catch (reason) {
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
  if (loading.value || disposed) return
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
    const voice = audio.value
    const request = buildRequest(output, prompt, {
      model: targetMode.value === 'temporary' ? temporary.model : route?.route_alias ?? group?.name,
      image: dataURL(image.value),
      audio: voice?.data ? { data: voice.data, format: voice.format, filename: voice.file.name, mime: voice.mime } : null,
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
        <form class="form-stack" autocomplete="off" @submit.prevent="submit">
          <fieldset>
            <legend>{{ t('outputMode') }}</legend>
            <div class="segmented segmented--two"><label><input v-model="outputMode" type="radio" value="text">{{ t('text') }}</label><label><input v-model="outputMode" type="radio" value="image">{{ t('generate') }}</label></div>
            <p v-if="creatingImage" class="field-help">{{ t('imageHelp') }}</p>
          </fieldset>
          <fieldset v-if="!creatingImage" role="radiogroup" aria-label="API">
            <legend>API</legend>
            <div class="segmented segmented--four">
              <label v-for="value in playgroundAPIs" :key="value" :class="{ 'segmented-disabled': value !== 'chat' && chatOnly }"><input v-model="prompt.api" type="radio" name="gw-playground-api" :value="value" :disabled="value !== 'chat' && Boolean(chatOnly)">{{ playgroundAPILabel(value) }}</label>
            </div>
            <small v-if="chatOnly" class="muted">{{ t(chatOnly) }}</small>
          </fieldset>
          <fieldset><legend>{{ t('targetType') }}</legend><div class="segmented segmented--three"><label :class="{ 'segmented-disabled': creatingImage }"><input v-model="targetMode" type="radio" value="temporary" :disabled="creatingImage">{{ t('temporary') }}</label><label><input v-model="targetMode" type="radio" value="route">Route</label><label><input v-model="targetMode" type="radio" value="group">Model Group</label></div></fieldset>
          <div v-if="targetMode === 'temporary'" class="temporary-box">
            <div class="privacy-note"><strong>{{ t('sessionOnly') }}</strong><span>{{ t('privacy') }}</span></div>
            <div class="form-grid">
              <label>{{ t('preset') }}<select v-model="urlPreset" @change="applyURLPreset"><option value="custom">{{ t('custom') }}</option><option v-for="preset in upstreamPresets" :key="preset.id" :value="preset.id">{{ preset.label }}</option></select></label>
              <label>Base URL<input v-model.trim="temporary.base_url" required type="url" name="playground_upstream_base_url" autocomplete="off" spellcheck="false" placeholder="https://api.example.com/v1" @input="urlPreset = 'custom'"></label>
            </div>
            <div class="form-grid">
              <label>{{ t('protocol') }}<select v-model="temporary.protocol"><option value="openai">OpenAI-compatible</option><option value="anthropic">Anthropic</option><option value="gemini">Gemini</option></select></label>
              <label>Model<input v-model.trim="temporary.model" required spellcheck="false"></label>
            </div>
            <label>{{ t('temporaryKey') }}<input v-model="temporary.api_key" required type="password" name="playground_temporary_api_key" autocomplete="new-password" data-form-type="other"></label>
          </div>
          <label v-else>{{ t('target') }}<select v-model="targetId" required><option value="" disabled>{{ t('select') }}</option><option v-for="option in targetOptions" :key="option.value" :value="option.value">{{ option.label }}</option></select></label>
          <p v-if="creatingImage && !targetOptions.length" class="inline-warning" role="status">{{ t(targetMode === 'group' ? 'noImageGroups' : 'noImageRoutes') }}</p>
          <div v-if="!creatingImage" class="form-stack">
            <label>{{ t('testAsKey') }}<select v-model="keyId"><option value="">{{ t('asAdmin') }}</option><option v-for="key in keys" :key="key.id" :value="String(key.id)">{{ key.name }}</option></select><small class="muted">{{ t('keyHelp') }}</small></label>
            <p v-if="keysError" class="inline-warning" role="status">{{ keysError() }}</p>
            <label v-if="conversation">{{ t('historyOptional') }}<textarea v-model="prompt.history_json" rows="5" spellcheck="false" placeholder="[]" /></label>
          </div>
          <label v-if="creatingImage || conversation">System Prompt<textarea v-model="prompt.system" rows="2" /></label>
          <label>{{ userLabels[mode] }}<textarea v-model="prompt.user" rows="6" :placeholder="userPlaceholders[mode]" /></label>
          <fieldset v-if="creatingImage">
            <legend>{{ t('imageOptions') }}</legend>
            <div class="form-grid">
              <label>{{ t('aspectRatio') }}<select v-model="prompt.aspect_ratio"><option value="">{{ t('default') }}</option><option v-for="ratio in imageAspectRatios" :key="ratio" :value="ratio">{{ ratio }}</option></select></label>
              <label>{{ t('imageSize') }}<select v-model="prompt.image_size"><option value="">{{ t('default') }}</option><option v-for="size in imageSizes" :key="size" :value="size">{{ size }}</option></select></label>
            </div>
            <small>{{ t('imageOptionsHint') }}</small>
          </fieldset>
          <fieldset v-if="mode !== 'image' && mode !== 'transcriptions'">
            <legend>{{ t('imageInput') }}</legend>
            <AttachmentInput :label="t('imageFormats')" accept=".png,.jpg,.jpeg,.gif,.webp,image/png,image/jpeg,image/gif,image/webp" :remove-label="t('removeImage')" :attachment="image" :support="attachmentSupport('image', target)" @select="selectImage($event)" @remove="image = null"><img :src="dataURL(image)" :alt="t('imagePreview')"></AttachmentInput>
            <small>{{ t('imageInputHelp', { block: imageBlocks[mode] }) }}</small>
          </fieldset>
          <fieldset v-if="mode === 'chat' || mode === 'transcriptions'">
            <legend>{{ mode === 'transcriptions' ? t('audioFile') : t('audioInput') }}</legend>
            <AttachmentInput
              :label="mode === 'transcriptions' ? t('transcriptionFormats') : t('chatAudioFormats')"
              :accept="mode === 'transcriptions' ? '.wav,.mp3,.m4a,.mp4,.mpeg,.mpga,.webm,.ogg,.flac,audio/*' : '.wav,.mp3,audio/wav,audio/mpeg'"
              :remove-label="t('removeAudio')" :attachment="audio" :support="attachmentSupport('audio', target)" @select="selectAudio($event)" @remove="audio = null"
            ><audio :src="dataURL(audio)" controls preload="metadata" /></AttachmentInput>
            <small v-if="mode === 'transcriptions'">{{ t('transcriptionHint') }}</small>
            <small v-else>{{ t('audioProtocol') }} <code>input_audio</code> {{ t('audioProtocolNote') }}</small>
          </fieldset>
          <div v-if="conversation" class="form-grid form-grid--three">
            <label>Temperature<input v-model="prompt.temperature" type="number" min="0" max="2" step="0.1" :placeholder="t('default')"></label>
            <label>Top P<input v-model="prompt.top_p" type="number" min="0" max="1" step="0.05" :placeholder="t('default')"></label>
            <label>Max Tokens<input v-model="prompt.max_tokens" type="number" min="1" :placeholder="t('default')"></label>
          </div>
          <ApiParameters v-if="!creatingImage" :prompt="prompt" />
          <div v-if="conversation" class="form-grid">
            <label>Reasoning / Thinking<select v-model="prompt.reasoning"><option value="default">Default</option><option v-for="effort in visibleEfforts" :key="effort" :value="effort">{{ effort === 'none' ? 'Off / None' : effort }}</option></select><small>{{ t('reasoningHint') }}</small></label>
            <label class="toggle-row toggle-row--compact"><input v-model="prompt.stream" type="checkbox"><span><strong>{{ t('upstreamSSE') }}</strong><small>{{ t('streamHint') }}</small></span></label>
          </div>
          <details class="advanced-fields">
            <summary>{{ conversation ? t('toolsAndAdvanced') : t('advanced') }}</summary>
            <template v-if="conversation">
              <label>Tools JSON<textarea v-model="prompt.tools_json" rows="5" spellcheck="false" :placeholder="mode === 'responses' ? '[{&quot;type&quot;:&quot;function&quot;,&quot;name&quot;:&quot;weather&quot;,&quot;parameters&quot;:{}}]' : '[{&quot;type&quot;:&quot;function&quot;,&quot;function&quot;:{&quot;name&quot;:&quot;weather&quot;,&quot;parameters&quot;:{}}}]'" /></label>
              <label>Tool Choice<input v-model="prompt.tool_choice" spellcheck="false" placeholder="auto / required / function name"></label>
            </template>
            <label>{{ t('advancedJSON') }}<textarea v-model="prompt.advanced_json" rows="5" spellcheck="false" placeholder='{"seed": 42}' /></label>
            <p class="field-help">{{ t(creatingImage ? 'advancedImageHint' : 'advancedHint') }}</p>
          </details>
          <button class="button button--primary button--block" type="submit" :disabled="loading || (creatingImage && !targetOptions.length)">{{ loading ? (creatingImage ? t('generating') : prompt.stream ? t('streaming') : t('sending')) : creatingImage ? t('generate') : t('send') }}</button>
          <p v-if="error" class="form-error" role="alert">{{ error }}</p>
        </form>
      </section>
      <PlaygroundOutput :result="result" :api="prompt.api" :continued="continued" @continue="continueConversation" />
    </div>
  </div>
</template>
