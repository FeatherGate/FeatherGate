import { defineMessages } from '../core.ts'

export const probeAccountNotesText = defineMessages({
  'balance_unavailable.glm': [
    '智谱官方公开文档未提供通用 REST 余额接口，请在智谱控制台查看余额和用量。',
    'Zhipu AI does not document a general REST balance endpoint. Check the Zhipu AI console for your balance and usage.',
  ],
  'balance_unavailable.qwen': [
    '阿里云 Model Studio 官方公开文档未提供简单的 API Key 余额接口，请在控制台查看余额和账单。',
    'Alibaba Cloud Model Studio does not document a simple balance endpoint for API keys. Check your balance and bills in the console.',
  ],
  'balance_unavailable.doubao': [
    '火山方舟的用量/计费接口属于管理面，需要 AK/SK 签名；当前探测器只有 Bearer API Key。',
    'Volcengine Ark requires AK/SK signatures for usage and billing requests. This probe only has a Bearer API key.',
  ],
  'balance_unavailable.qianfan': [
    '百度千帆余额接口需要 AccessKey/SecretKey 签名，不能用模型 API Key 直接查询。',
    'Baidu Qianfan requires an AccessKey/SecretKey signature to check your balance. A model API key alone is insufficient.',
  ],
  'balance_unavailable.minimax': [
    'MiniMax 普通 API Key 的余额由官方控制台管理，公开文档未提供通用余额 REST 接口。',
    'Check the MiniMax console for the balance of a standard API key. The public documentation lists no general REST balance endpoint.',
  ],
  'balance_unavailable.hunyuan': [
    '腾讯混元的计费信息在腾讯云控制台查看，未提供可用的 Bearer 余额接口。',
    'Check Tencent Hunyuan billing in the Tencent Cloud console. There is no balance endpoint that accepts a Bearer token.',
  ],
  'balance_unavailable.baichuan': [
    '百川官方公开文档未提供通用 REST 余额接口，请在开放平台控制台查看。',
    'Baichuan AI does not document a general REST balance endpoint. Check the Baichuan console for your balance.',
  ],
  'balance_unavailable.yi': [
    '零一万物官方公开文档未提供通用 REST 余额接口，请在开放平台控制台查看。',
    '01.AI does not document a general REST balance endpoint. Check the developer console for your balance.',
  ],
  'balance_unavailable.openai': [
    'OpenAI 账单接口不属于普通 API Key 的通用模型探测接口，未在此处调用。',
    'OpenAI billing is outside the standard model probe for API keys. The probe skipped billing requests.',
  ],
  'balance_unavailable.anthropic': [
    'Anthropic 官方未提供可由普通 API Key 查询余额的通用接口。',
    'Anthropic does not offer a general balance endpoint for standard API keys.',
  ],
  'balance_unavailable.gemini': [
    'Gemini 的配额和账单由 Google Cloud/AI Studio 管理，未在此处猜测余额接口。',
    'Google Cloud and AI Studio manage Gemini quotas and billing. The probe only checks documented balance endpoints.',
  ],
  'balance_unavailable.feathergate': [
    '当前网关预设没有上游账户余额接口。',
    'This gateway preset has no upstream account balance endpoint.',
  ],
})
