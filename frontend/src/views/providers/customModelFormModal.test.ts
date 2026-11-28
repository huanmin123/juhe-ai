import { readFileSync } from 'node:fs'
import path from 'node:path'

import { describe, expect, it } from 'vitest'

import type { ProviderModelPricing, ProviderModelUpsertPayload } from '@/types/domain'
import {
  buildCustomModelMutationPatch,
  buildCustomModelPayload,
  clearCustomModelPricesOutsideCategory,
  createCustomModelFormFromPricing,
  defaultMediaPricingForCategory,
  emptyCustomModelForm,
  hasCustomModelMutationChanges,
  mediaPricingUnitsForCategory,
  type CustomModelForm
} from './customProviderModelForm'
import { getModelCategory } from './providerModelFormatters'

// 契约：docs/functions/模型广场页与供应商目录退役设计.md §3、§4.3。
// 表单创建/编辑载荷的构建核心在 customProviderModelForm 纯函数域，直接测函数；
// 注：vitest 配置未接入 @vitejs/plugin-vue（依赖也无 @vue/test-utils），
// .vue 文件无法在单测中导入挂载，CustomModelFormModal 的薄层组装（管理员写入门控、
// global 固定作用域、expectedUpdatedAt 组装、saved 契约、api 接线）按项目惯例
// 对组件源码做锚点断言（UsageSummaryTags.test.ts 先例）。

const componentSource = readFileSync(path.resolve(process.cwd(), 'src/views/providers/CustomModelFormModal.vue'), 'utf8')
// 模板含嵌套 <template v-if> 块，取最后一个 </template> 才是根模板闭合。
const templateSource = componentSource.slice(componentSource.indexOf('<template>'), componentSource.lastIndexOf('</template>'))
const plainScriptSource = componentSource.slice(
  componentSource.indexOf('<script lang="ts">'),
  componentSource.indexOf('<script setup lang="ts">')
)
const setupSource = componentSource.slice(componentSource.indexOf('<script setup lang="ts">'))

function globalTextForm(overrides: Partial<CustomModelForm> = {}): CustomModelForm {
  return {
    ...emptyCustomModelForm,
    scope: 'global',
    model: ' gpt-5.5-pro ',
    status: 'active',
    mode: 'text',
    supportedApiProtocols: ['responses', 'chat_completions'],
    supportedServiceTiers: ['priority'],
    supportedReasoningEfforts: ['high'],
    inputUsdPer1M: 1.25,
    outputUsdPer1M: 10,
    serviceTierPrices: { priority: { inputUsdPer1M: 2.5 } },
    ...overrides
  }
}

describe('媒体模型分类（mode 投影例外）', () => {
  it('Gemini generate_content 图像行投影为 chat 时仍按 mediaPricing.unit 归为图像并保留模板', () => {
    const record = {
      providerCode: 'gemini',
      model: 'gemini-3.1-flash-image',
      source: 'built-in',
      scope: 'built_in',
      status: 'active',
      supportsPromptCaching: false,
      supportsServiceTier: false,
      defaultReasoningEffort: null,
      mode: 'chat',
      supportedApiProtocols: ['generate_content', 'stream_generate_content'],
      outputModalities: ['text', 'image'],
      mediaPricing: {
        version: 1,
        unit: 'image',
        baseUsd: 0.0672,
        baseTier: '1k',
        tierMultipliers: { '1k': 1, '2k': 1.6, '4k': 3 }
      },
      hasMediaPricing: true
    } as ProviderModelPricing
    expect(getModelCategory(record)).toBe('image')
    const form = createCustomModelFormFromPricing(record, [])
    expect(form.mode).toBe('image')
    expect(form.mediaPricing?.unit).toBe('image')
  })
})

describe('创建载荷构建（customProviderModelForm 纯函数域）', () => {
  it('global scope 载荷：model 去空格、字段全集随载荷下发', () => {
    const payload = buildCustomModelPayload(globalTextForm({ configurationTemplateId: 'tpl-1' }), 'text', {
      includeRequestCapabilities: true,
      includePrices: true,
      includeDefaultReasoningEffort: false
    })
    expect(payload).toMatchObject({
      scope: 'global',
      model: 'gpt-5.5-pro',
      status: 'active',
      mode: 'text',
      configurationTemplateId: 'tpl-1',
      supportedApiProtocols: ['responses', 'chat_completions'],
      supportedServiceTiers: ['priority'],
      supportedReasoningEfforts: ['high'],
      defaultReasoningEffort: null,
      inputUsdPer1M: 1.25,
      outputUsdPer1M: 10,
      serviceTierPrices: { priority: { inputUsdPer1M: 2.5 } }
    })
  })

  it('模型 ID 为空白时无载荷（表单层提示「请填写模型 ID」的判定基础）', () => {
    const payload = buildCustomModelPayload(globalTextForm({ model: '   ' }), 'text')
    expect(payload).toBeUndefined()
  })

  it('能力声明三键：基础段始终下发（不随 includeRequestCapabilities 门控），矩阵键过滤为协议子集并剔除空数组键', () => {
    const form = globalTextForm({
      supportedApiProtocols: ['responses', 'chat_completions'],
      supportedToolsByProtocol: { responses: ['function_calling'], chat_completions: [], legacy_protocol: ['web_search'] },
      inputModalities: ['text', 'image'],
      outputModalities: ['text']
    })
    const payload = buildCustomModelPayload(form, 'text', { includeRequestCapabilities: true, includePrices: false })
    expect(payload?.supportedToolsByProtocol).toEqual({ responses: ['function_calling'] })
    expect(payload?.inputModalities).toEqual(['text', 'image'])
    expect(payload?.outputModalities).toEqual(['text'])
  })

  it('能力声明默认值：未声明时随载荷下发空矩阵与空模态数组（PATCH 整值替换语义的基线形态）', () => {
    const payload = buildCustomModelPayload(globalTextForm(), 'text')
    expect(payload?.supportedToolsByProtocol).toEqual({})
    expect(payload?.inputModalities).toEqual([])
    expect(payload?.outputModalities).toEqual([])
  })
})

describe('编辑差量 PATCH 载荷（customProviderModelForm 纯函数域）', () => {
  const baseline: Partial<ProviderModelUpsertPayload> = {
    status: 'active',
    mode: 'text',
    inputUsdPer1M: 1.25,
    outputUsdPer1M: 10,
    serviceTierPrices: { priority: { inputUsdPer1M: 2.5 } }
  }

  it('基线与当前载荷比对仅保留变更字段，携带 expectedUpdatedAt 组装为 PATCH 载荷', () => {
    const current = { ...baseline, outputUsdPer1M: 12 }
    const patch = buildCustomModelMutationPatch(baseline, current)
    expect(Object.keys(patch)).toEqual(['outputUsdPer1M'])
    expect(hasCustomModelMutationChanges(patch)).toBe(true)
    // CustomModelFormModal 的 buildProviderModelEditPatch 即该差量 + 乐观锁版本的组装。
    const patchPayload = { expectedUpdatedAt: '2026-10-28T00:00:00Z', ...patch }
    expect(patchPayload).toEqual({ expectedUpdatedAt: '2026-10-28T00:00:00Z', outputUsdPer1M: 12 })
  })

  it('与基线完全一致时无变更，不发 PATCH（表单层提示「没有需要保存的修改」）', () => {
    const patch = buildCustomModelMutationPatch(baseline, { ...baseline })
    expect(hasCustomModelMutationChanges(patch)).toBe(false)
  })

  it('内置模型编辑载荷：defaultReasoningEffort 随载荷下发（includeDefaultReasoningEffort: true 门）', () => {
    const payload = buildCustomModelPayload(
      globalTextForm({ defaultReasoningEffort: 'high' }),
      'text',
      { includeRequestCapabilities: true, includePrices: true, includeDefaultReasoningEffort: true }
    )
    expect(payload?.defaultReasoningEffort).toBe('high')
  })

  it('能力声明 diff：三键在 editable keys 中，矩阵/模态变更进 PATCH，其余字段不误报', () => {
    const baselinePayload = buildCustomModelPayload(globalTextForm(), 'text') as Partial<ProviderModelUpsertPayload>
    const current: Partial<ProviderModelUpsertPayload> = {
      ...baselinePayload,
      supportedToolsByProtocol: { responses: ['function_calling'] },
      outputModalities: ['text', 'image']
    }
    const patch = buildCustomModelMutationPatch(baselinePayload, current)
    expect(Object.keys(patch).sort()).toEqual(['outputModalities', 'supportedToolsByProtocol'])
    expect(patch.supportedToolsByProtocol).toEqual({ responses: ['function_calling'] })
    expect(patch.outputModalities).toEqual(['text', 'image'])
    expect(hasCustomModelMutationChanges(buildCustomModelMutationPatch(baselinePayload, { ...baselinePayload }))).toBe(false)
  })
})

describe('CustomModelFormModal 组件契约（源码级锚点）', () => {
  it('写入门控：仅管理面管理员可编辑有 id 的 builtin/global 行，openEdit 首个守卫走该判定', () => {
    expect(plainScriptSource).toContain('if (!record.id || !isManagementView) return false')
    expect(plainScriptSource).toContain("return record.scope === 'built_in' || record.scope === 'global'")
    expect(setupSource).toContain('if (!canEditProviderModelRecord(record, props.isManagementView)) return')
  })

  it('创建固定 global：不再有作用域选择、归属 props 与归属 query，创建请求只带载荷', () => {
    expect(plainScriptSource).not.toContain('providerModelOperationQueryParams')
    expect(setupSource).not.toContain('systemAccounts')
    expect(setupSource).not.toContain('systemAccountFilter')
    expect(setupSource).not.toContain('请先选择模型归属用户')
    expect(setupSource).toContain("customModelForm.scope = 'global'")
    expect(setupSource).toContain('api.providers.createModel(targetProviderCode, payload)')
  })

  it('编辑 PATCH 组装：expectedUpdatedAt + 仅变更字段，编辑后就地合并 props.models 后 emit updated', () => {
    expect(plainScriptSource).toContain('const patch = buildCustomModelMutationPatch(baseline, current)')
    expect(plainScriptSource).toContain('return { expectedUpdatedAt, patch }')
    expect(setupSource).toContain('expectedUpdatedAt: editPatch.expectedUpdatedAt')
    expect(setupSource).toContain('mergeProviderModelMutationResult(props.models, result, editPatch.patch)')
    expect(setupSource).toContain("emit('saved', { kind: 'updated', result: merged })")
  })

  it('saved 契约：created/updated/deleted 三种负载，created/deleted 后由父级重载', () => {
    expect(plainScriptSource).toContain("kind: 'created' | 'updated' | 'deleted'")
    expect(setupSource).toContain("emit('saved', { kind: 'created', result })")
    expect(setupSource).toContain("emit('saved', { kind: 'deleted', result: record })")
  })

  it('api 接线：createModel/updateModel/deleteModel 走现有写接口，删除自含确认与错误原文透出', () => {
    expect(setupSource).toContain('api.providers.updateModel(targetProviderCode, editingCustomModelId.value,')
    expect(setupSource).toContain('api.providers.createModel(targetProviderCode, payload)')
    expect(setupSource).toContain('api.providers.deleteModel(record.providerCode, id)')
    expect(setupSource).toContain('extractModelErrorMessage(error, \'自定义模型删除失败\')')
    expect(setupSource).toContain('Modal.confirm(')
  })

  it('公开入口：openCreate/openEdit/deleteCustomModel 经 defineExpose 暴露', () => {
    expect(setupSource).toContain('defineExpose({')
    expect(setupSource).toMatch(/defineExpose\(\{[^}]*openCreate[^}]*openEdit[^}]*deleteCustomModel/s)
  })

  it('模板契约：820px modal 与字段全集自 ProvidersView 原样平移；个人模型作用域已退役', () => {
    expect(templateSource).toContain('width="820px"')
    for (const label of [
      '配置模板',
      '模型 ID',
      '状态',
      '用途',
      '接口协议',
      '服务等级',
      '思考能力',
      '默认思考级别',
      '发布时间',
      '停用日期',
      '上下文',
      '最大输入',
      '最大输出'
    ]) {
      expect(templateSource).toContain(label)
    }
    expect(templateSource).not.toContain('作用域')
    expect(templateSource).not.toContain('个人模型')
    expect(templateSource).not.toContain('全局模型')
    expect(setupSource).toContain('Token 计费 · USD / 1M Token')
    expect(setupSource).toContain('图像计费 · USD')
    expect(setupSource).toContain('音频计费 · USD')
  })

  it('能力声明编辑区：仅 custom 路径显示，输入/输出模态下拉与逐协议工具矩阵接线', () => {
    expect(templateSource).toContain('<template v-if="!editingBuiltInModel">')
    expect(templateSource).toContain('label="输入模态"')
    expect(templateSource).toContain('label="输出模态"')
    expect(templateSource).toContain(':options="modelModalityOptions"')
    expect(templateSource).toContain(':label="`工具矩阵 · ${formatApiProtocol(protocol)}`"')
    expect(templateSource).toContain('v-model:value="customModelForm.supportedToolsByProtocol[protocol]"')
    expect(templateSource).toContain(':options="modelToolOptions"')
    expect(templateSource.match(/v-for="protocol in customModelForm\.supportedApiProtocols"/g)?.length).toBe(1)
  })

  it('能力声明矩阵清理与重置：协议变化清除越界矩阵键，reset 恢复三键默认，built_in 编辑剥离三键', () => {
    expect(setupSource).toContain('watch(() => [...customModelForm.supportedApiProtocols]')
    expect(setupSource).toContain('delete customModelForm.supportedToolsByProtocol[protocol]')
    expect(setupSource).toContain('supportedToolsByProtocol: {},')
    expect(setupSource).toContain('inputModalities: [...emptyCustomModelForm.inputModalities]')
    expect(setupSource).toContain('outputModalities: [...emptyCustomModelForm.outputModalities]')
    expect(setupSource).toContain('supportedToolsByProtocol: _supportedToolsByProtocol')
    expect(setupSource).toContain('inputModalities: _inputModalities')
    expect(setupSource).toContain('outputModalities: _outputModalities')
  })
})

describe('自定义视频模型计量单位（按秒 / 按次）', () => {
  it('视频分类允许 second/call，图像/音频单位固定', () => {
    expect(mediaPricingUnitsForCategory('video')).toEqual(['second', 'call'])
    expect(mediaPricingUnitsForCategory('image')).toEqual(['image'])
    expect(mediaPricingUnitsForCategory('audio')).toEqual(['second'])
    expect(mediaPricingUnitsForCategory('text')).toEqual([])
  })

  it('默认模板按 unit 生成：call 无档位，second 保持 720p 锚点', () => {
    expect(defaultMediaPricingForCategory('video', 'call')).toEqual({
      version: 1,
      unit: 'call',
      baseUsd: 0,
      baseTier: '',
      tierMultipliers: {}
    })
    expect(defaultMediaPricingForCategory('video', 'second')).toMatchObject({
      unit: 'second',
      baseTier: '720p',
      tierMultipliers: { '720p': 1 }
    })
  })

  it('分类切换不误清视频 call 模板，切到音频时回落按秒', () => {
    const form = {
      ...emptyCustomModelForm,
      mediaPricing: { version: 1 as const, unit: 'call' as const, baseUsd: 2.4, baseTier: '', tierMultipliers: {} }
    }
    clearCustomModelPricesOutsideCategory(form, 'video')
    expect(form.mediaPricing.unit).toBe('call')
    expect(form.mediaPricing.baseUsd).toBe(2.4)

    clearCustomModelPricesOutsideCategory(form, 'audio')
    expect(form.mediaPricing).toMatchObject({ unit: 'second', baseTier: '', tierMultipliers: {} })
  })
})
