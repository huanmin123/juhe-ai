<template>
  <section class="form-section">
    <!-- 2026-11-21 五域退役（AI账户上游接口能力设计 §3）：「上游接口能力」仅对话域
         账户渲染；图像/音频/视频/向量/重排无此配置，上游不支持时返回上游原始错误。 -->
    <a-form-item
      v-if="declarationConfigVisible"
      label="上游接口能力"
      tooltip="声明这个账号真实上游支持的接口形态。未勾选的上游请求不会进入该账号候选；OAuth 账号按来源能力只读。"
    >
      <div class="endpoint-mode-grid">
        <a-checkbox
          v-for="option in endpointModeOptions"
          :key="option.value"
          :checked="form.supportedEndpointModes.includes(option.value)"
          :disabled="endpointModesDisabled"
          @change="setModeEnabled(option.value, $event.target.checked)"
        >
          {{ option.label }}
        </a-checkbox>
      </div>
    </a-form-item>
    <a-form-item label="账号模型别名" :tooltip="modelMappingTooltip">
      <div v-if="form.modelMappings.length" class="model-mapping-list">
        <div v-for="(mapping, index) in form.modelMappings" :key="index" class="model-mapping-item">
          <div class="model-mapping-row">
            <a-select
              v-model:value="mapping.sourceEndpointFamily"
              :disabled="authorizedEditing"
              :options="protocolOptions"
              class="model-mapping-endpoint"
              placeholder="映射协议"
              @change="handleMappingProtocolChange(mapping)"
            />
            <a-auto-complete
              v-model:value="mapping.sourceModel"
              allow-clear
              :disabled="authorizedEditing"
              :dropdown-match-select-width="false"
              :dropdown-style="{ minWidth: '320px' }"
              :filter-option="false"
              :options="mappingSourceModelOptionsFor(mapping)"
              placeholder="客户端模型（可输入，末尾 * 通配）"
              @dropdown-visible-change="handleSourceModelDropdown"
              @search="handleSourceModelSearch"
            />
            <SwapRightOutlined class="model-mapping-arrow" />
            <a-select
              v-model:value="mapping.targetSupportedModel"
              allow-clear
              :disabled="authorizedEditing"
              :dropdown-match-select-width="false"
              :dropdown-style="{ minWidth: '320px' }"
              option-filter-prop="label"
              :options="mappingTargetOptions"
              placeholder="账户支持项"
              show-search
            />
            <div class="model-mapping-actions">
              <a-switch v-model:checked="mapping.enabled" :disabled="authorizedEditing" />
              <a-tooltip title="删除别名">
                <a-button type="text" danger :disabled="authorizedEditing" @click="removeModelMapping(index)">
                  <template #icon><DeleteOutlined /></template>
                </a-button>
              </a-tooltip>
            </div>
          </div>
          <div v-if="accountModelMappingOutboundPreview(mapping)" class="model-mapping-preview">
            <span>{{ accountModelMappingOutboundPreview(mapping) }}</span>
          </div>
        </div>
      </div>
      <a-button v-if="!authorizedEditing" block type="dashed" @click="addModelMapping">
        <template #icon><PlusOutlined /></template>
        新增别名
      </a-button>
    </a-form-item>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { DeleteOutlined, PlusOutlined, SwapRightOutlined } from '@ant-design/icons-vue'
import type { ProviderProtocolProfileDefinition } from '@/types/domain'
import type { AccountFormModel } from './accountFormTypes'
import {
  accountModelMappingSourceModelOptions,
  type AccountModelMappingModelOption
} from './accountModelMappingModelOptions'
import {
  accountModelMappingOutboundPreview
} from './accountModelMappingInput'
import { normalizeSupportedModelInputs, supportModelMatchModeOf } from './accountSupportedModels'
import { accountEndpointModeOptionsForProfile } from './accountEndpointModes'
import {
  allowedEndpointModesFor,
  capabilityDomainSupportsDeclaration
} from './accountCapabilityDomains'
import {
  accountModelMappingProtocolOptions,
  accountModelMappingTargetForSource,
  defaultAccountModelMappingProtocol,
  isAccountModelMappingProtocolOptionAllowed
} from './accountModelMappingProtocolMatrix'

const props = defineProps<{
  authorizedEditing: boolean
  form: AccountFormModel
  isOAuthForm: boolean
  isManagementView: boolean
  /** 映射客户端模型候选：跨供应商全量目录（仅作输入建议，不参与保存门禁）。 */
  mappingSourceModelOptions: ModelMappingSourceModelOption[]
  /** 账户支持项投影（含未保存项）；目标下拉只从这里取。 */
  mappingUpstreamModelOptions: ModelMappingSourceModelOption[]
  selectedProtocolProfile?: ProviderProtocolProfileDefinition
}>()

const emit = defineEmits<{
  (event: 'mapping-source-model-options-open', open: boolean): void
  (event: 'mapping-source-model-options-search', value: string): void
}>()

type ModelMappingSourceModelOption = AccountModelMappingModelOption

const activeProfile = computed(() => props.selectedProtocolProfile ?? props.form)
const modelMappingTooltip = computed(() => (
  '客户端协议与上游协议强制一致（含 Gemini 流式归一）；客户端模型可输入目录外名字，末尾单星表示前缀通配；上游支持项只能从本账户支持模型中选择，并预览实际出站名。'
))
const endpointModeOptions = computed(() => {
  // 2026-11-21 五域退役：勾选区仅对话域渲染（对话锚集合 ∩ 供应商词表）。
  const allowedModes = new Set(allowedEndpointModesFor({
    capabilityDomain: props.form.capabilityDomain,
    providerCode: props.form.providerCode,
    profile: activeProfile.value,
    accountType: props.form.type
  }))
  return accountEndpointModeOptionsForProfile(activeProfile.value).filter((option) => allowedModes.has(option.value))
})

// 「上游接口能力」勾选区仅对话域可见（五域声明集退役，设计 §3）。
const declarationConfigVisible = computed(() => capabilityDomainSupportsDeclaration(props.form.capabilityDomain))

const endpointModesDisabled = computed(() => props.authorizedEditing || props.isOAuthForm)

function setModeEnabled(mode: AccountFormModel['supportedEndpointModes'][number], enabled: boolean): void {
  props.form.supportedEndpointModes = enabled
    ? [...new Set([...props.form.supportedEndpointModes, mode])]
    : props.form.supportedEndpointModes.filter((item) => item !== mode)
}

// 单协议下拉（10 个协议等价选项）：按协议档案、能力域与账户实际 endpoint modes 过滤。
const protocolOptions = computed(() => (
  accountModelMappingProtocolOptions.filter((option) => (
    isAccountModelMappingProtocolOptionAllowed(option, modelMappingProtocolContext())
  ))
))

// 修改协议时同时写入 source/target 两个持久化字段（UI 投影，不新增列）。
function handleMappingProtocolChange(
  mapping: AccountFormModel['modelMappings'][number]
): void {
  mapping.targetEndpointFamily = accountModelMappingTargetForSource(mapping.sourceEndpointFamily)
}

function mappingSourceModelOptionsFor(mapping: AccountFormModel['modelMappings'][number]) {
  return accountModelMappingSourceModelOptions({
    sourceEndpointFamily: mapping.sourceEndpointFamily,
    options: props.mappingSourceModelOptions
  })
}

function handleSourceModelDropdown(open: boolean): void {
  emit('mapping-source-model-options-open', open)
}

function handleSourceModelSearch(value: string): void {
  emit('mapping-source-model-options-search', value)
}

// 目标支持项候选（含未保存项）：目录不是门禁，按名字与模式展示，不按目录协议过滤。
const mappingTargetOptions = computed(() => normalizeSupportedModelInputs(
  props.mappingUpstreamModelOptions.map((option) => ({
    model: option.value,
    matchMode: supportModelMatchModeOf(option.value)
  }))
).map((item) => ({
  label: item.model,
  value: item.model
})))

function addModelMapping(): void {
  const option = defaultAccountModelMappingProtocol(modelMappingProtocolContext())
  props.form.modelMappings.push({
    sourceModel: '',
    sourceMatchMode: 'exact',
    sourceEndpointFamily: option.source,
    targetSupportedModel: '',
    targetEndpointFamily: option.upstream,
    enabled: true
  })
}

function removeModelMapping(index: number): void {
  props.form.modelMappings.splice(index, 1)
}

function modelMappingProtocolContext() {
  return {
    providerProfile: props.selectedProtocolProfile ?? props.form,
    supportedEndpointModes: props.form.supportedEndpointModes,
    // 五域映射不做声明集目标族能力门（结构门保留，设计 §6.2）。
    capabilityDomain: props.form.capabilityDomain
  }
}
</script>

<style scoped>
.form-section {
  min-width: 0;
  padding: 0 0 16px;
  border-bottom: 1px solid var(--juhe-border);
  background: transparent;
}

.form-help {
  margin-top: 4px;
  color: var(--juhe-muted);
  font-size: 12px;
}

.model-mapping-list {
  display: grid;
  gap: 8px;
  min-width: 0;
  margin-bottom: 8px;
}

.endpoint-mode-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 8px 16px;
  align-items: center;
}

.endpoint-mode-grid :deep(.ant-checkbox-wrapper) {
  min-width: 0;
  white-space: normal;
}

.endpoint-mode-grid :deep(.ant-checkbox + span) {
  min-width: 0;
  line-height: 1.5;
}

.compatibility-capability-list {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  min-height: 32px;
  align-items: center;
}

.model-mapping-item {
  display: grid;
  gap: 4px;
  min-width: 0;
  padding: 8px;
  border: 1px solid var(--juhe-border);
  border-radius: 8px;
}

.model-mapping-row {
  display: grid;
  grid-template-columns: minmax(126px, 148px) minmax(0, 1fr) 18px minmax(0, 1fr) auto;
  gap: 8px;
  align-items: center;
  min-width: 0;
}

.model-mapping-preview {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  padding-left: 2px;
  color: var(--juhe-muted);
  font-size: 12px;
}

.model-mapping-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 4px;
  min-width: max-content;
}

.model-mapping-endpoint {
  width: 100%;
}

.model-mapping-arrow {
  color: var(--juhe-muted);
  font-size: 16px;
}

.strategy-help {
  margin-top: -8px;
  margin-bottom: 16px;
}

.form-section :deep(.ant-select),
.form-section :deep(.ant-picker),
.form-section :deep(.ant-input),
.form-section :deep(.ant-input-number) {
  width: 100%;
  min-width: 0;
  max-width: 100%;
}

.form-section :deep(.ant-form-item-control-input-content) {
  min-width: 0;
  max-width: 100%;
}

@media (max-width: 720px) {
  .model-mapping-row {
    grid-template-columns: minmax(0, 1fr);
  }

  .model-mapping-arrow {
    display: none;
  }

  .model-mapping-actions {
    justify-content: flex-end;
  }
}

@media (max-width: 576px) {
  .endpoint-mode-grid {
    grid-template-columns: 1fr;
    gap: 8px 16px;
  }
}

.endpoint-mode-group {
  min-width: 0;
}
</style>
