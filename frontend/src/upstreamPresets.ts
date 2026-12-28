import { providerText as t } from './i18n/messages/providers.ts'
import { gatewayURL } from './buildPreset.ts'
import type { Protocol } from './types.ts'

export interface UpstreamPreset {
  id: string
  label: string
  url: string
  protocol: Protocol
}

export const upstreamPresets = [
  { id: 'deepseek', get label() { return t('deepseek') }, url: 'https://api.deepseek.com', protocol: 'openai' },
  { id: 'openai', get label() { return t('openai') }, url: 'https://api.openai.com/v1', protocol: 'openai' },
  { id: 'gemini', get label() { return t('gemini') }, url: 'https://generativelanguage.googleapis.com/v1beta', protocol: 'gemini' },
  { id: 'anthropic', get label() { return t('anthropic') }, url: 'https://api.anthropic.com', protocol: 'anthropic' },
  { id: 'glm', get label() { return t('glm') }, url: 'https://open.bigmodel.cn/api/paas/v4', protocol: 'openai' },
  { id: 'kimi', get label() { return t('kimi') }, url: 'https://api.moonshot.cn/v1', protocol: 'openai' },
  { id: 'qwen', get label() { return t('qwen') }, url: 'https://dashscope.aliyuncs.com/compatible-mode/v1', protocol: 'openai' },
  { id: 'doubao', get label() { return t('doubao') }, url: 'https://ark.cn-beijing.volces.com/api/v3', protocol: 'openai' },
  { id: 'qianfan', get label() { return t('qianfan') }, url: 'https://qianfan.baidubce.com/v2', protocol: 'openai' },
  { id: 'minimax', get label() { return t('minimax') }, url: 'https://api.minimaxi.com/v1', protocol: 'openai' },
  { id: 'siliconflow', get label() { return t('siliconflow') }, url: 'https://api.siliconflow.cn/v1', protocol: 'openai' },
  { id: 'stepfun', get label() { return t('stepfun') }, url: 'https://api.stepfun.com/v1', protocol: 'openai' },
  { id: 'hunyuan', get label() { return t('hunyuan') }, url: 'https://api.hunyuan.cloud.tencent.com/v1', protocol: 'openai' },
  { id: 'baichuan', get label() { return t('baichuan') }, url: 'https://api.baichuan-ai.com/v1', protocol: 'openai' },
  { id: 'yi', get label() { return t('yi') }, url: 'https://api.lingyiwanwu.com/v1', protocol: 'openai' },
  { id: 'feathergate', label: 'FeatherGate', url: gatewayURL, protocol: 'openai' },
] as const satisfies readonly UpstreamPreset[]

export type UpstreamPresetID = typeof upstreamPresets[number]['id'] | 'custom'

export function findUpstreamPreset(id: UpstreamPresetID) {
  return upstreamPresets.find((preset) => preset.id === id)
}

export function matchUpstreamPreset(url: string, protocol: Protocol): UpstreamPresetID {
  return upstreamPresets.find((preset) => preset.url === url && preset.protocol === protocol)?.id ?? 'custom'
}
