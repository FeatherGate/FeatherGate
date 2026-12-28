import { keyText as t } from './i18n/messages/keys.ts'
import type { ForcedReasoningEffort, KeyReasoningPolicy, KeyReasoningRule, PublicModel, ReasoningEffort, Route } from './types.ts'

export const reasoningEfforts: ReasoningEffort[] = [
  'none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'adaptive',
]

export function effectiveReasoningEfforts(route?: Route): ReasoningEffort[] {
  if (!route || !Array.isArray(route.supported_reasoning_efforts)) return reasoningEfforts
  return reasoningEfforts.filter((effort) => route.supported_reasoning_efforts?.includes(effort))
}

export const forcedReasoningEfforts = reasoningEfforts as ForcedReasoningEffort[]

// Editing must not mutate list data or discard overrides for hidden models.
// Model permissions and the thinking policy are independent settings.
export function cloneReasoningPolicy(value?: KeyReasoningPolicy | null): KeyReasoningPolicy {
  const cloneRule = (rule?: KeyReasoningRule): KeyReasoningRule => rule?.mode === 'force'
    ? { mode: 'force', effort: rule.effort }
    : { mode: 'follow' }
  return {
    default: cloneRule(value?.default),
    models: Object.fromEntries(Object.entries(value?.models ?? {}).map(([model, rule]) => [model, cloneRule(rule)])),
  }
}

export function setReasoningMode(rule: KeyReasoningRule, mode: string) {
  rule.mode = mode === 'force' ? 'force' : 'follow'
  if (rule.mode === 'force') rule.effort ??= 'medium'
  else delete rule.effort
}

export function allowedReasoningModels(models: PublicModel[], permissionMode: 'all' | 'selected', allowedModels: string[]) {
  const allowed = new Set(allowedModels)
  return [...new Map(models.filter(model => permissionMode === 'all' || allowed.has(model.id)).map(model => [model.id, model])).values()]
}

export function reasoningModelMatches(model: string, search: string) {
  return model.toLocaleLowerCase().includes(search.trim().toLocaleLowerCase())
}

export function reasoningPolicyModels(models: PublicModel[], policy: KeyReasoningPolicy, permissionMode: 'all' | 'selected', allowedModels: string[]) {
  const visible = new Map(models.map(model => [model.id, model]))
  const allowed = new Set(allowedReasoningModels(models, permissionMode, allowedModels).map(model => model.id))
  return Object.entries(policy.models ?? {}).map(([id, rule]) => ({
    id, rule, kind: visible.get(id)?.kind, applicable: allowed.has(id),
    unavailableReason: !visible.has(id) ? t('invisible') : !allowed.has(id) ? t('notPermitted') : '',
  }))
}

export function reasoningPolicySummary(value?: KeyReasoningPolicy | null): string {
  const rule = value?.default
  const base = rule?.mode === 'force' ? t('force', { effort: rule.effort ?? t('unset') }) : t('client')
  const count = Object.keys(value?.models ?? {}).length
  return count ? t('summary', { base, count }) : base
}

// Levels a key may force on a model, as the gateway reports them.
export function forceableEfforts(models: PublicModel[], id: string): ForcedReasoningEffort[] {
  const allowed = models.find((model) => model.id === id)?.supported_reasoning_efforts
  return forcedReasoningEfforts.filter((effort) => effort !== 'adaptive' && allowed?.includes(effort))
}

export function checkForcedEfforts(policy: KeyReasoningPolicy, models: PublicModel[], permissionMode: 'all' | 'selected', allowedModels: string[]) {
  const forceable = (id: string, rule: KeyReasoningRule) => forceableEfforts(models, id).includes(rule.effort as ForcedReasoningEffort)
  for (const [id, rule] of Object.entries(policy.models ?? {})) {
    if (rule.mode === 'force' && !forceable(id, rule)) throw new Error(t('invalidLevel', { id, effort: rule.effort ?? t('unset') }))
  }
  if (policy.default.mode !== 'force') return
  const inheriting = models.filter(({ id }) => (permissionMode === 'all' || allowedModels.includes(id)) && !Object.hasOwn(policy.models ?? {}, id))
  if (!inheriting.length || inheriting.some(({ id }) => !forceable(id, policy.default))) throw new Error(t('invalidDefault'))
}

export function reasoningPolicyPayload(policy: KeyReasoningPolicy): KeyReasoningPolicy {
  const result = cloneReasoningPolicy(policy)
  for (const rule of [result.default, ...Object.values(result.models ?? {})]) {
    if (rule.mode === 'force' && !forcedReasoningEfforts.includes(rule.effort as ForcedReasoningEffort)) {
      throw new Error(t('invalidEffort'))
    }
  }
  if (!Object.keys(result.models ?? {}).length) delete result.models
  return result
}
