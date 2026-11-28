import type {
  ProviderModelApiProtocol,
  ProviderModelMediaPricing,
  ProviderModelMode,
  ProviderModelPricing,
  ProviderModelPriceSet,
  ProviderModelReasoningEffort,
  ProviderModelServiceTier,
  CustomProviderModelScope,
  ProviderModelStatus,
  ProviderModelUpsertPayload
} from '@/types/domain'

import {
  categoryFromModeOrModel,
  directPriceFieldKeys,
  directPriceFieldsByCategory,
  getModelCategory,
  modelModeOptions,
  modelStatusOptions,
  type DirectPriceFieldKey,
  type ModelCategoryKey
} from './providerModelFormatters'

export interface CustomModelForm {
  id?: string
  scope: CustomProviderModelScope
  model: string
  status: ProviderModelStatus
  mode: ProviderModelMode
  supportedApiProtocols: ProviderModelApiProtocol[]
  /** 「协议 × 工具」能力声明矩阵：键跟随 supportedApiProtocols（watch 清理越界键），空数组键在载荷构建时剔除。 */
  supportedToolsByProtocol: Record<string, string[]>
  inputModalities: string[]
  outputModalities: string[]
  supportedServiceTiers: ProviderModelServiceTier[]
  supportedReasoningEfforts: ProviderModelReasoningEffort[]
  defaultReasoningEffort?: ProviderModelReasoningEffort
  configurationTemplateId?: string
  releaseDate?: string
  shutdownDate?: string
  contextWindowTokens?: number
  maxInputTokens?: number
  maxOutputTokens?: number
  inputUsdPer1M?: number
  outputUsdPer1M?: number
  cachedInputUsdPer1M?: number
  cacheWriteUsdPer1M?: number
  cacheWrite1hUsdPer1M?: number
  cacheStorageUsdPer1MPerHour?: number
  serviceTierPrices: Record<string, ProviderModelPriceSet>
  imageInputUsdPer1M?: number
  imageOutputUsdPer1M?: number
  audioInputUsdPer1M?: number
  audioOutputUsdPer1M?: number
  outputUsdPerImage?: number
  /** 统一媒体价格（图像/音频/视频）；存在时不再提交 legacy 价格键。 */
  mediaPricing?: ProviderModelMediaPricing
}

export const emptyCustomModelForm: CustomModelForm = {
  scope: 'global',
  model: '',
  status: 'active',
  mode: 'text',
  supportedApiProtocols: ['responses', 'chat_completions'],
  supportedToolsByProtocol: {},
  inputModalities: [],
  outputModalities: [],
  supportedServiceTiers: [],
  supportedReasoningEfforts: [],
  serviceTierPrices: {}
}

export function createCustomModelFormFromPricing(
  record: ProviderModelPricing,
  _providerModels: ProviderModelPricing[]
): CustomModelForm {
  const form: CustomModelForm = {
    id: record.id,
    // 个人目录退役后表单只创建 global；built_in 行的价格改配识别由编辑入口持有
    // （record.scope === 'built_in' 走 buildBuiltInModelPayload），不写入表单作用域。
    scope: 'global',
    model: record.model,
    status: record.status ?? 'active',
    mode: getModelCategory(record),
    supportedApiProtocols: [...(record.supportedApiProtocols ?? [])],
    supportedToolsByProtocol: cloneToolsByProtocol(record.supportedToolsByProtocol),
    inputModalities: [...(record.inputModalities ?? [])],
    outputModalities: [...(record.outputModalities ?? [])],
    supportedServiceTiers: normalizeServiceTiers(record.supportedServiceTiers),
    supportedReasoningEfforts: normalizeReasoningEfforts(record.supportedReasoningEfforts),
    defaultReasoningEffort: record.defaultReasoningEffort ?? undefined,
    releaseDate: record.releaseDate,
    shutdownDate: record.shutdownDate,
    contextWindowTokens: record.contextWindowTokens,
    maxInputTokens: record.maxInputTokens,
    maxOutputTokens: record.maxOutputTokens,
    inputUsdPer1M: normalizePriceInput(record.inputUsdPer1M),
    outputUsdPer1M: normalizePriceInput(record.outputUsdPer1M),
    cachedInputUsdPer1M: normalizePriceInput(record.cachedInputUsdPer1M),
    cacheWriteUsdPer1M: normalizePriceInput(record.cacheWriteUsdPer1M),
    cacheWrite1hUsdPer1M: normalizePriceInput(record.cacheWrite1hUsdPer1M),
    cacheStorageUsdPer1MPerHour: normalizePriceInput(record.cacheStorageUsdPer1MPerHour),
    serviceTierPrices: cloneServiceTierPrices(record.serviceTierPrices),
    imageInputUsdPer1M: normalizePriceInput(record.imageInputUsdPer1M),
    imageOutputUsdPer1M: normalizePriceInput(record.imageOutputUsdPer1M),
    audioInputUsdPer1M: normalizePriceInput(record.audioInputUsdPer1M),
    audioOutputUsdPer1M: normalizePriceInput(record.audioOutputUsdPer1M),
    outputUsdPerImage: normalizePriceInput(record.outputUsdPerImage),
    mediaPricing: cloneMediaPricing(record.mediaPricing)
  }

  const category = categoryFromModeOrModel(form.mode, form.model)
  clearCustomModelPricesOutsideCategory(form, category)
  return form
}

export function buildCustomModelPayload(
  form: CustomModelForm,
  category: ModelCategoryKey,
  options: { includeRequestCapabilities?: boolean; includePrices?: boolean; includeDefaultReasoningEffort?: boolean } = {}
): ProviderModelUpsertPayload | undefined {
  const model = form.model.trim()
  if (!model) return undefined
  const payload: ProviderModelUpsertPayload = {
    scope: form.scope,
    model,
    status: form.status,
    mode: form.mode,
    supportedApiProtocols: [...form.supportedApiProtocols],
    // 能力声明三键挂在基础段、始终下发（与 supportedApiProtocols 同层）；
    // 矩阵键过滤为 ⊆ supportedApiProtocols 并剔除空数组键（后端校验同款约束）。
    supportedToolsByProtocol: customModelToolsByProtocolPayload(form),
    inputModalities: [...form.inputModalities],
    outputModalities: [...form.outputModalities],
    releaseDate: trimToNull(form.releaseDate),
    shutdownDate: trimToNull(form.shutdownDate),
    contextWindowTokens: numberToNull(form.contextWindowTokens),
    maxInputTokens: numberToNull(form.maxInputTokens),
    maxOutputTokens: numberToNull(form.maxOutputTokens)
  }
  if (form.configurationTemplateId) {
    payload.configurationTemplateId = form.configurationTemplateId
  }
  if (options.includePrices !== false) {
    // 统一媒体价格与 legacy 价格键互斥（后端按键存在与否 400）：启用模板时
    // 只发 mediaPricing，连 null 占位也不能带。
    if (category !== 'text' && form.mediaPricing) {
      payload.mediaPricing = cloneMediaPricing(form.mediaPricing)
    } else {
      payload.serviceTierPrices = cloneServiceTierPrices(form.serviceTierPrices)
      Object.assign(payload, buildCustomModelDirectPricePayload(form, category))
    }
  }
  if (options.includeRequestCapabilities) {
    const supportedReasoningEfforts = category === 'text'
      ? normalizeReasoningEfforts(form.supportedReasoningEfforts)
      : []
    payload.supportedServiceTiers = category === 'text'
      ? normalizeServiceTiers(form.supportedServiceTiers)
      : []
    payload.supportedReasoningEfforts = supportedReasoningEfforts
    payload.defaultReasoningEffort = options.includeDefaultReasoningEffort === true && supportedReasoningEfforts.includes(form.defaultReasoningEffort ?? '')
      ? form.defaultReasoningEffort
      : null
  }
  return payload
}

export function buildCustomModelMutationPatch(
  baseline: Partial<ProviderModelUpsertPayload>,
  current: Partial<ProviderModelUpsertPayload>
): Partial<ProviderModelUpsertPayload> {
  const patch: Partial<ProviderModelUpsertPayload> = {}
  for (const key of editableProviderModelPayloadKeys) {
    if (providerModelPayloadValuesEqual(baseline[key], current[key])) continue
    Object.assign(patch, { [key]: cloneProviderModelPayloadValue(current[key]) })
  }
  return patch
}

export function hasCustomModelMutationChanges(patch: Partial<ProviderModelUpsertPayload>): boolean {
  return Object.keys(patch).length > 0
}

export function clearCustomModelGptCapabilities(form: CustomModelForm): void {
  form.supportedServiceTiers = []
  form.supportedReasoningEfforts = []
  form.defaultReasoningEffort = undefined
}

export function normalizeCustomModelRequestCapabilities(form: CustomModelForm): void {
  form.supportedServiceTiers = normalizeServiceTiers(form.supportedServiceTiers)
  form.supportedReasoningEfforts = normalizeReasoningEfforts(form.supportedReasoningEfforts)
  if (!form.supportedReasoningEfforts.includes(form.defaultReasoningEffort ?? '')) {
    form.defaultReasoningEffort = undefined
  }
}

export function applyConfigurationTemplateToCustomModelForm(
  form: CustomModelForm,
  providerModels: ProviderModelPricing[],
  id?: string
): void {
  const templateID = trimToUndefined(id)
  if (!templateID) return
  const template = providerModels.find((item) => item.id === templateID)
  if (!template) return
  const category = getModelCategory(template)
  form.configurationTemplateId = templateID
  form.mode = category
  form.supportedApiProtocols = [...(template.supportedApiProtocols ?? [])]
  form.supportedServiceTiers = normalizeServiceTiers(template.supportedServiceTiers)
  form.supportedReasoningEfforts = normalizeReasoningEfforts(template.supportedReasoningEfforts)
  form.defaultReasoningEffort = undefined
  form.contextWindowTokens = template.contextWindowTokens
  form.maxInputTokens = template.maxInputTokens
  form.maxOutputTokens = template.maxOutputTokens
  form.releaseDate = template.releaseDate
  form.shutdownDate = template.shutdownDate
  const visibleFields = new Set(directPriceFieldsByCategory[category])
  for (const field of directPriceFieldKeys) {
    form[field] = visibleFields.has(field) ? normalizePriceInput(template[field]) : undefined
  }
  form.serviceTierPrices = cloneServiceTierPrices(template.serviceTierPrices)
  form.mediaPricing = cloneMediaPricing(template.mediaPricing)
  reconcileCustomModelServiceTierPrices(form)
}

export function reconcileCustomModelServiceTierPrices(form: CustomModelForm): void {
  const tiers = normalizeServiceTiers(form.supportedServiceTiers)
  const current = form.serviceTierPrices
  form.supportedServiceTiers = tiers
  form.serviceTierPrices = Object.fromEntries(tiers.map((tier) => [tier, { ...(current[tier] ?? {}) }]))
}

export function availableCustomModelStatusOptions(_canManagePrices: boolean, _originalStatus?: ProviderModelStatus) {
  return modelStatusOptions
}

const gptServiceTierValues: ProviderModelServiceTier[] = ['priority', 'flex']
const gptReasoningEffortValues: ProviderModelReasoningEffort[] = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max']

export function buildCustomModelCapabilityOptions(
  providerCode: string,
  serviceTiers: ProviderModelServiceTier[],
  reasoningEfforts: ProviderModelReasoningEffort[]
) {
  const isGpt = providerCode.trim().toLowerCase() === 'gpt'
  return {
    serviceTiers: capabilityOptions([...(isGpt ? gptServiceTierValues : []), ...serviceTiers], formatServiceTier),
    reasoningEfforts: capabilityOptions(
      [...(isGpt ? gptReasoningEffortValues : []), ...reasoningEfforts].filter((value) => value !== 'none'),
      formatReasoningEffort
    )
  }
}

/** 价格区仅管理面管理员可见：个人模型退役后写操作只有管理员维护 global 与 builtin 改配。 */
export function canManageModelPricesForView(isManagementView: boolean, isAdmin: boolean): boolean {
  return isManagementView && isAdmin
}

export function availableCustomModelModeOptions(providerCode: string, providerModels: ProviderModelPricing[]) {
  const code = providerCode.trim().toLowerCase()
  const categories = new Set<ModelCategoryKey>(['text'])
  for (const item of providerModels) categories.add(getModelCategory(item))
  if (code === 'gpt') {
    categories.add('image')
  }
  return modelModeOptions.filter((option) => categories.has(option.value))
}

/** 表单回填价格归一：Number() 天然去尾零（0.10000000 → 0.1、2.00000000 → 2），数值等价不损精度。 */
function normalizePriceInput(value?: number | null): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? Number(value) : undefined
}

function cloneServiceTierPrices(value?: Record<string, ProviderModelPriceSet>): Record<string, ProviderModelPriceSet> {
  return Object.fromEntries(
    Object.entries(value ?? {}).map(([tier, prices]) => [
      tier,
      Object.fromEntries(
        Object.entries(prices)
          .filter(([, v]) => typeof v === 'number' && Number.isFinite(v))
          .map(([k, v]) => [k, Number(v)])
      )
    ])
  )
}

function cloneToolsByProtocol(value?: Record<string, string[]>): Record<string, string[]> {
  return Object.fromEntries(Object.entries(value ?? {}).map(([protocol, tools]) => [protocol, [...tools]]))
}

function customModelToolsByProtocolPayload(form: CustomModelForm): Record<string, string[]> {
  const protocols = new Set<string>(form.supportedApiProtocols)
  return Object.fromEntries(
    Object.entries(form.supportedToolsByProtocol)
      .filter(([protocol, tools]) => protocols.has(protocol) && tools.length > 0)
      .map(([protocol, tools]) => [protocol, [...tools]])
  )
}

const editableProviderModelPayloadKeys = [
  'status',
  'mode',
  'supportedApiProtocols',
  'supportedToolsByProtocol',
  'inputModalities',
  'outputModalities',
  'supportedServiceTiers',
  'supportedReasoningEfforts',
  'defaultReasoningEffort',
  'releaseDate',
  'shutdownDate',
  'contextWindowTokens',
  'maxInputTokens',
  'maxOutputTokens',
  'inputUsdPer1M',
  'outputUsdPer1M',
  'cachedInputUsdPer1M',
  'cacheWriteUsdPer1M',
  'cacheWrite1hUsdPer1M',
  'cacheStorageUsdPer1MPerHour',
  'serviceTierPrices',
  'imageInputUsdPer1M',
  'imageOutputUsdPer1M',
  'audioInputUsdPer1M',
  'audioOutputUsdPer1M',
  'outputUsdPerImage',
  'mediaPricing'
] as const satisfies ReadonlyArray<keyof ProviderModelUpsertPayload>

function providerModelPayloadValuesEqual(left: unknown, right: unknown): boolean {
  if (left === right) return true
  if (left === undefined || right === undefined) return false
  return JSON.stringify(left) === JSON.stringify(right)
}

function cloneProviderModelPayloadValue<T>(value: T): T {
  if (Array.isArray(value)) return [...value] as T
  if (value && typeof value === 'object') return structuredClone(value)
  return value
}

export function clearCustomModelPricesOutsideCategory(form: CustomModelForm, category: ModelCategoryKey): void {
  const visibleFields = new Set(directPriceFieldsByCategory[category])
  for (const field of directPriceFieldKeys) {
    if (!visibleFields.has(field)) {
      form[field] = undefined
    }
  }
  if (category !== 'text') {
    form.serviceTierPrices = {}
    const allowedUnits = mediaPricingUnitsForCategory(category)
    if (form.mediaPricing && !allowedUnits.includes(form.mediaPricing.unit)) {
      form.mediaPricing = defaultMediaPricingForCategory(category)
    }
  } else {
    form.mediaPricing = undefined
  }
}

function buildCustomModelDirectPricePayload(form: CustomModelForm, category: ModelCategoryKey) {
  const visibleFields = new Set(directPriceFieldsByCategory[category])
  const payload: Partial<Record<DirectPriceFieldKey, number | null>> = {}
  for (const field of directPriceFieldKeys) {
    payload[field] = !visibleFields.has(field)
      ? null
      : numberToNull(form[field])
  }
  return payload
}

export const mediaPricingVideoTiers = ['480p', '720p', '1080p', '1440p', '2160p'] as const
export const mediaPricingImageTiers = ['1k', '2k', '4k'] as const
export const mediaPricingVideoUnits = ['second', 'call'] as const

/** 媒体分类允许的计量单位：视频可按秒或按次（3D 等无时长产物），图像按张，音频按秒。 */
export function mediaPricingUnitsForCategory(category: ModelCategoryKey): ProviderModelMediaPricing['unit'][] {
  if (category === 'video') return [...mediaPricingVideoUnits]
  if (category === 'image') return ['image']
  if (category === 'audio') return ['second']
  return []
}

/** 默认统一媒体模板：视频 720p / 图片 1k 锚点，音频无档位；视频可按次（无档位）。 */
export function defaultMediaPricingForCategory(category: ModelCategoryKey, unit?: ProviderModelMediaPricing['unit']): ProviderModelMediaPricing | undefined {
  if (category === 'video') {
    if (unit === 'call') {
      return { version: 1, unit: 'call', baseUsd: 0, baseTier: '', tierMultipliers: {} }
    }
    return {
      version: 1,
      unit: 'second',
      baseUsd: 0,
      baseTier: '720p',
      tierMultipliers: { '480p': 0.5, '720p': 1, '1080p': 2, '1440p': 3, '2160p': 5 }
    }
  }
  if (category === 'image') {
    return {
      version: 1,
      unit: 'image',
      baseUsd: 0,
      baseTier: '1k',
      tierMultipliers: { '1k': 1, '2k': 1.6, '4k': 3 }
    }
  }
  if (category === 'audio') {
    return { version: 1, unit: 'second', baseUsd: 0, baseTier: '', tierMultipliers: {} }
  }
  return undefined
}

export function mediaPricingTiers(pricing: ProviderModelMediaPricing | undefined): string[] {
  if (!pricing) return []
  return Object.keys(pricing.tierMultipliers)
}

export function cloneMediaPricing(pricing: ProviderModelMediaPricing | null | undefined): ProviderModelMediaPricing | undefined {
  if (!pricing) return undefined
  return {
    version: 1,
    unit: pricing.unit,
    baseUsd: pricing.baseUsd,
    baseTier: pricing.baseTier,
    tierMultipliers: { ...pricing.tierMultipliers }
  }
}

function trimToUndefined(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() ? value.trim() : undefined
}

function trimToNull(value: unknown): string | null {
  return trimToUndefined(value) ?? null
}

function numberToNull(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null
}

function normalizeServiceTiers(value: unknown): ProviderModelServiceTier[] {
  if (!Array.isArray(value)) return []
  return uniqueCapabilityTokens(value)
}

function normalizeReasoningEfforts(value: unknown): ProviderModelReasoningEffort[] {
  if (!Array.isArray(value)) return []
  return uniqueCapabilityTokens<ProviderModelReasoningEffort>(value).filter((effort) => effort !== 'none')
}

function uniqueCapabilityTokens<TValue extends string>(values: unknown[]): TValue[] {
  const output: TValue[] = []
  const seen = new Set<string>()
  for (const value of values) {
    if (typeof value !== 'string') continue
    const normalized = value.trim()
    if (!/^[a-z0-9][a-z0-9._-]{0,63}$/i.test(normalized) || seen.has(normalized)) continue
    seen.add(normalized)
    output.push(normalized as TValue)
  }
  return output
}

function capabilityOptions<TValue extends string>(values: TValue[], label: (value: TValue) => string) {
  return uniqueCapabilityTokens<TValue>(values).map((value) => ({ value, label: label(value) }))
}

function formatServiceTier(value: ProviderModelServiceTier): string {
  if (value === 'priority') return 'Priority'
  if (value === 'flex') return 'Flex'
  return value
}

function formatReasoningEffort(value: ProviderModelReasoningEffort): string {
  if (value === 'none') return '关闭'
  if (value === 'minimal') return 'Minimal'
  if (value === 'low') return 'Low'
  if (value === 'medium') return 'Medium'
  if (value === 'high') return 'High'
  if (value === 'xhigh') return 'XHigh'
  if (value === 'max') return 'Max'
  return value
}
