<template>
  <section class="form-section" autocomplete="off">
    <template v-if="isGoogleOAuth && editing">
      <a-alert class="form-alert" type="info" show-icon message="Gemini Google OAuth 使用用户授权 Refresh Token 自动换取 Access Token；可留空 Refresh Token 以使用尚未过期的 Access Token。" />
      <a-alert
        v-if="connectorFieldsError"
        class="form-alert"
        type="error"
        show-icon
        message="连接器凭据规则加载失败"
        :description="connectorFieldsErrorMessage"
      >
        <template #action>
          <a-button size="small" @click="retryConnectorFields">重试</a-button>
        </template>
      </a-alert>
      <a-alert
        v-else-if="connectorFieldsUnavailable"
        class="form-alert"
        type="warning"
        show-icon
        message="连接器凭据规则不可用"
        :description="connectorFieldsUnavailableMessage"
      />
      <a-form-item label="OAuth 类型"><a-segmented v-model:value="form.oauthType" :options="geminiOAuthTypeOptions" block disabled /></a-form-item>
      <a-form-item v-if="geminiSupportsTierId" label="额度层级"><a-select v-model:value="form.tierId" :options="geminiTierOptions" /></a-form-item>
      <a-form-item v-if="geminiSupportsProjectId" label="GCP Project ID"><a-input v-model:value="form.projectId" placeholder="已保存的 OAuth 运行项目" /></a-form-item>
      <a-form-item label="Access Token"><a-textarea v-model:value="form.accessToken" :rows="3" autocomplete="off" placeholder="粘贴 Google Access Token" /></a-form-item>
      <a-form-item label="Refresh Token">
        <a-textarea v-model:value="form.refreshToken" :rows="3" autocomplete="off" placeholder="粘贴 Google OAuth Refresh Token" />
      </a-form-item>
      <template v-if="geminiRequiresClientCredentials">
        <a-form-item label="Client ID"><a-input v-model:value="form.googleClientId" autocomplete="off" /></a-form-item>
        <a-form-item label="Client Secret">
          <a-input-password v-model:value="form.googleClientSecret" autocomplete="off" />
        </a-form-item>
      </template>
      <a-form-item label="Quota Project ID"><a-input v-model:value="form.googleQuotaProjectId" placeholder="可选，用于 x-goog-user-project" /></a-form-item>
    </template>

    <template v-else-if="editing">
      <a-form-item label="Access Token">
        <a-textarea
          v-model:value="form.accessToken"
          :rows="3"
          autocomplete="off"
          data-lpignore="true"
          data-1p-ignore="true"
          data-form-type="other"
          placeholder="粘贴完整 Access Token"
        />
      </a-form-item>
      <a-form-item label="Refresh Token">
        <a-textarea
          v-model:value="form.refreshToken"
          :rows="3"
          autocomplete="off"
          data-lpignore="true"
          data-1p-ignore="true"
          data-form-type="other"
          placeholder="粘贴完整 Refresh Token"
        />
      </a-form-item>
    </template>

    <template v-else-if="isGoogleOAuth">
      <AccountOAuthAuthorizePanel
        :auth-loading="authLoading"
        :auth-result="authResult"
        :form="form"
        :oauth-mode-options="oauthModeOptions"
        :manual-alert-message="geminiRequiresClientCredentials
          ? '使用自己的 Google OAuth 客户端授权；浏览器会跳转到本地回调地址（页面打不开是正常的），复制地址栏完整 URL，或包含 code/state 的授权结果粘贴。'
          : '使用内置 Gemini CLI OAuth 客户端授权；Google 授权完成后页面会直接显示一串授权代码，复制它粘贴到下方即可；若浏览器跳转到本地回调地址，也可以粘贴地址栏完整 URL。'"
        manual-authorize-step-text="登录 Google 并完成授权"
        :refresh-token-alert-message="geminiRequiresClientCredentials
          ? '已有 Google Refresh Token 时可直接换取 Access Token；Client ID 与 Client Secret 必须和签发该令牌的客户端一致。'
          : '已有 Gemini CLI Refresh Token 时可直接换取 Access Token。'"
        access-token-alert-message="也可以直接录入当前可用的 Google Access Token。"
        refresh-token-placeholder="粘贴 Google OAuth Refresh Token"
        access-token-placeholder="粘贴 Google Access Token"
        @copy-auth-url="$emit('copy-auth-url', $event)"
        @generate-auth-url="$emit('generate-auth-url')"
        @open-auth-url="$emit('open-auth-url')"
      >
        <template #credentials>
          <a-alert
            v-if="connectorFieldsError"
            class="form-alert"
            type="error"
            show-icon
            message="连接器凭据规则加载失败"
            :description="connectorFieldsErrorMessage"
          >
            <template #action>
              <a-button size="small" @click="retryConnectorFields">重试</a-button>
            </template>
          </a-alert>
          <a-alert
            v-else-if="connectorFieldsUnavailable"
            class="form-alert"
            type="warning"
            show-icon
            message="连接器凭据规则不可用"
            :description="connectorFieldsUnavailableMessage"
          />
          <a-form-item label="OAuth 类型">
            <a-segmented v-model:value="form.oauthType" :options="geminiOAuthTypeOptions" block />
          </a-form-item>
          <a-form-item v-if="geminiSupportsTierId" label="额度层级">
            <a-select v-model:value="form.tierId" :options="geminiTierOptions" />
          </a-form-item>
          <a-form-item v-if="geminiSupportsProjectId" label="GCP Project ID" :required="geminiProjectIdRequired">
            <a-input v-model:value="form.projectId" :placeholder="geminiProjectIdPlaceholder" />
          </a-form-item>
          <template v-if="geminiRequiresClientCredentials && form.oauthMode !== 'access_token'">
            <a-form-item label="Client ID" :required="clientIDRequired">
              <a-input v-model:value="form.googleClientId" autocomplete="off" placeholder="Google OAuth Client ID" />
            </a-form-item>
            <a-form-item label="Client Secret" :required="clientSecretRequired">
              <a-input-password v-model:value="form.googleClientSecret" autocomplete="off" placeholder="Google OAuth Client Secret" />
            </a-form-item>
          </template>
          <a-form-item label="Quota Project ID">
            <a-input v-model:value="form.googleQuotaProjectId" placeholder="可选，用于 x-goog-user-project" />
          </a-form-item>
        </template>
      </AccountOAuthAuthorizePanel>
    </template>

    <template v-else-if="isOpenAI">
      <AccountOAuthAuthorizePanel
        :auth-loading="authLoading"
        :auth-result="authResult"
        :form="form"
        :oauth-mode-options="oauthModeOptions"
        manual-alert-message="浏览器授权后会跳转到本地回调地址（页面打不开是正常的）：复制地址栏完整 URL 粘贴回来；也支持 code#state 形态。"
        manual-authorize-step-text="登录 OpenAI 并复制跳转地址"
        callback-placeholder="粘贴跳转后的完整回调 URL（需含 code 与 state），或 code#state"
        @copy-auth-url="$emit('copy-auth-url', $event)"
        @generate-auth-url="$emit('generate-auth-url')"
        @open-auth-url="$emit('open-auth-url')"
      >
        <template #credentials>
          <a-form-item v-if="form.oauthMode === 'refresh_token'" label="Client ID">
            <a-input v-model:value="form.googleClientId" autocomplete="off" placeholder="可选；留空使用内置 Codex Client ID" />
          </a-form-item>
        </template>
      </AccountOAuthAuthorizePanel>
    </template>

    <template v-else-if="isAnthropicOAuth">
      <AccountOAuthAuthorizePanel
        :auth-loading="authLoading"
        :auth-result="authResult"
        :form="form"
        :oauth-mode-options="oauthModeOptions"
        manual-alert-message="Claude 授权完成后页面会直接显示一串授权代码：复制它粘贴到下方（code#state 或纯 code 均可）；若浏览器跳转到回调地址，也可以粘贴地址栏完整 URL。"
        manual-authorize-step-text="登录 Claude 并复制页面显示的授权代码"
        callback-placeholder="粘贴 Claude 页面显示的授权代码（code#state 或纯 code），或完整回调 URL"
        refresh-token-alert-message="已有 Anthropic Refresh Token 时可直接粘贴，后端会重新换取 Access Token。"
        access-token-alert-message="也可以直接录入已有的 Anthropic OAuth / Claude Code Access Token。"
        access-token-placeholder="粘贴 CLAUDE_CODE_OAUTH_TOKEN / ANTHROPIC_AUTH_TOKEN"
        optional-refresh-token-placeholder="可选；如已有 Refresh Token 一并保存"
        @copy-auth-url="$emit('copy-auth-url', $event)"
        @generate-auth-url="$emit('generate-auth-url')"
        @open-auth-url="$emit('open-auth-url')"
      />
    </template>

    <template v-else-if="isGrokOAuth">
      <AccountOAuthAuthorizePanel
        :auth-loading="authLoading"
        :auth-result="authResult"
        :form="form"
        :oauth-mode-options="oauthModeOptions"
        manual-alert-message="打开授权链接后，xAI 授权页面会直接显示一串授权代码：复制这串代码粘贴到下方提交（不是网址）。若浏览器自动跳转到本地回调地址，也可以粘贴地址栏完整 URL。"
        manual-authorize-step-text="登录 xAI 并复制页面显示的授权代码"
        callback-placeholder="粘贴 xAI 授权页面显示的授权代码，或跳转后的完整回调 URL"
        paste-step-text="直接粘贴授权代码"
        callback-tooltip="推荐直接粘贴授权页面显示的那串授权代码；也兼容跳转后的完整回调 URL（含 code 与 state）。代码短时效且一次性，生成链接后请尽快完成。"
        refresh-token-alert-message="已有 Grok Refresh Token 时可直接换取新的 Access Token。"
        access-token-alert-message="也可以直接录入当前可用的 Grok OAuth Access Token。"
        refresh-token-placeholder="粘贴 Grok OAuth Refresh Token"
        access-token-placeholder="粘贴 Grok OAuth Access Token"
        @copy-auth-url="$emit('copy-auth-url', $event)"
        @generate-auth-url="$emit('generate-auth-url')"
        @open-auth-url="$emit('open-auth-url')"
      />
    </template>

    <a-alert v-else class="form-alert" type="warning" show-icon message="该供应商的 OAuth 创建流程尚未开放。" />

    <AccountNameField
      v-if="!editing"
      :form="form"
      hint="自动生成，可修改"
    />

    <!-- 支持模型/检查模型渲染即必填；仅 chat 域托管四家 OAuth 创建态隐藏
         （后端 CreateOAuthAccount 自动派生，创建成功后弹窗转入编辑态继续调整）。 -->
    <a-form-item v-if="renderModelFields" required>
      <template #label>
        <div class="supported-models-label">
          <span>支持模型</span>
          <a-tooltip title="声明这个 OAuth 账户实际支持的上游模型；账户必须至少选择一个模型，模型映射右侧只能从这里选择。">
            <QuestionCircleOutlined class="supported-models-help" />
          </a-tooltip>
          <a-tooltip title="从上游同步可新增模型">
            <a-button
              class="supported-models-refresh-button"
              size="small"
              type="text"
              aria-label="从上游同步可新增模型"
              :loading="modelSyncing"
              @click.stop="$emit('refresh-models')"
            >
              <template #icon><SyncOutlined /></template>
            </a-button>
          </a-tooltip>
        </div>
      </template>
      <AccountSupportedModelsSelect
        v-model="form.supportedModels"
        :options="modelOptions"
        :loading="modelsLoading"
        :models-truncated="modelsTruncated"
        placeholder="选择或输入这个账户支持的上游模型"
        @dropdown-visible-change="$emit('model-options-open', $event)"
        @search="$emit('model-options-search', $event)"
      />
      <div v-if="modelsSettled && !modelsLoading && modelOptions.length === 0" class="supported-models-empty-hint">
        该供应商在此域暂无可用目录模型
      </div>
    </a-form-item>
    <AccountHealthCheckModelField
      v-if="renderModelFields && !connectionTest"
      :editing="editing"
      :form="form"
      :model-options="modelOptions"
      :models-loading="modelsLoading"
      :protocol-code="protocolCode"
      :protocol-version="protocolVersion"
    />
  </section>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined, SyncOutlined } from '@ant-design/icons-vue'
import { computed, ref, watch } from 'vue'
import { api } from '@/api/client'
import type { GeminiOAuthCapabilities } from '@/api/domains/geminiOAuth'
import { extractApiErrorMessage } from '@/shared/apiError'
import { isXaiProviderCode } from '@/shared/providerProtocol'
import type { AccountSupportedEndpointMode, OAuthAuthURLResult } from '@/types/domain'
import {
  connectorCredentialDefaultValue,
  connectorCredentialField,
  connectorCredentialFieldRequired,
  connectorCredentialOptions
} from './accountConnectorCredentialFields'
import { useConnectorCredentialFields } from './useConnectorCredentialFields'
import { capabilityDomainIsMedia, accountUsesConnectionTest, type AccountCapabilityDomain } from './accountCapabilityDomains'
import AccountHealthCheckModelField from './AccountHealthCheckModelField.vue'
import AccountNameField from './AccountNameField.vue'
import AccountSupportedModelsSelect from './AccountSupportedModelsSelect.vue'
import AccountOAuthAuthorizePanel from './AccountOAuthAuthorizePanel.vue'
import type { AccountFormModel } from './accountFormTypes'
import type { AccountModelSelectOption } from './accountEditFormPayload'

const props = withDefaults(defineProps<{
  authLoading: boolean
  authResult?: OAuthAuthURLResult
  capabilityDomain?: AccountCapabilityDomain
  editing: boolean
  form: AccountFormModel
  isAnthropicOAuth: boolean
  isOpenAI: boolean
  isGoogleOAuth: boolean
  isManagementView: boolean
  modelOptions: AccountModelSelectOption[]
  modelSyncing?: boolean
  modelsLoading: boolean
  /** 模型候选已完成一次取数（加载成功或失败）；用于域内空目录提示。 */
  modelsSettled?: boolean
  /** 最近一次浏览取数命中 50 条窗口时在下拉面板底部提示可搜索。 */
  modelsTruncated?: boolean
  profileDefaultEndpointModes: AccountSupportedEndpointMode[]
  protocolCode?: string
  protocolVersion?: string
  title: string
}>(), {
  capabilityDomain: 'chat'
})

// 媒体域（video/audio/image）经统一向导复用本组件。支持模型/检查模型
// 仅在「chat 域托管四家（gpt/anthropic/gemini/xai）OAuth 创建态 + 后端会派生模型
// 的授权形态」隐藏——托管派生只存在于 code/refresh_token/sso 三形态（oauthmgmt
// CreateOAuthAccount）；access_token 直录走普通 create 端点，后端对空支持模型硬
// 拒绝，必须渲染两字段让用户必填。编辑态、媒体域创建态与非托管供应商创建态照旧
// 渲染且必填。
const mediaDomain = computed(() => capabilityDomainIsMedia(props.capabilityDomain))
const connectionTest = computed(() =>
  accountUsesConnectionTest(props.capabilityDomain, props.form.supportedEndpointModes))
const managedOAuthDefaultsAllowed = computed(() => (
  !mediaDomain.value
  && ['oauth', 'google_oauth'].includes(props.form.type)
  && ['gpt', 'anthropic', 'gemini', 'xai'].includes(props.form.providerCode)
))
const renderModelFields = computed(() => (
  props.editing
  || mediaDomain.value
  || !managedOAuthDefaultsAllowed.value
  || props.form.oauthMode === 'access_token'
))

const oauthModeOptions = computed(() => {
  if (props.isAnthropicOAuth || props.isGoogleOAuth || isGrokOAuth.value) {
    return [
      { label: '官方 OAuth', value: 'manual' as const },
      { label: '粘贴 Refresh Token', value: 'refresh_token' as const },
      { label: '直接 Token', value: 'access_token' as const },
      ...(isGrokOAuth.value ? [{ label: 'SSO 导入', value: 'sso_cookie' as const }] : [])
    ]
  }
  return [
    { label: '手动授权', value: 'manual' as const },
    { label: '粘贴 Refresh Token', value: 'refresh_token' as const }
  ]
})

const isGrokOAuth = computed(() => isXaiProviderCode(props.form.providerCode) && props.form.type === 'oauth')
const fallbackGeminiOAuthTypes = [
  { label: 'Code Assist', oauthType: 'code_assist' as const, requiresClientCredentials: false, supportsProjectId: true, supportsTierId: true, supportedEndpointModes: ['generate_content_json', 'generate_content_sse'] as AccountSupportedEndpointMode[] },
  { label: 'Google One', oauthType: 'google_one' as const, requiresClientCredentials: false, supportsProjectId: true, supportsTierId: true, supportedEndpointModes: ['generate_content_json', 'generate_content_sse'] as AccountSupportedEndpointMode[] },
  { label: 'AI Studio', oauthType: 'ai_studio' as const, requiresClientCredentials: true, supportsProjectId: true, supportsTierId: true, supportedEndpointModes: [] as AccountSupportedEndpointMode[] }
]
const geminiCapabilities = ref<GeminiOAuthCapabilities>()
let geminiCapabilitiesRequestId = 0
const availableGeminiOAuthTypes = computed(() => geminiCapabilities.value?.oauthTypes.length
  ? geminiCapabilities.value.oauthTypes
  : fallbackGeminiOAuthTypes)
const selectedGeminiCapability = computed(() => availableGeminiOAuthTypes.value.find((item) => item.oauthType === props.form.oauthType))

// 凭据字段形状（必填/条件必填/枚举取值）只读 connector-options 投影；
// oauthType/endpoint mode 等现有能力文档仍由 gemini capabilities 提供。
const connectorIdentity = () => ({
  vendorCode: props.form.providerCode,
  accountType: props.form.type,
  oauthType: props.form.oauthType,
  profileId: props.form.providerProtocolProfileId
})
const { fields: connectorFields, loaded: connectorFieldsLoaded, loading: connectorFieldsLoading, error: connectorFieldsError, retry: retryConnectorFields } = useConnectorCredentialFields({
  domain: () => props.capabilityDomain,
  enabled: () => props.isGoogleOAuth,
  identityKey: () => [
    props.form.providerCode,
    props.form.type,
    props.form.oauthType,
    props.form.providerProtocolProfileId
  ].join('\n'),
  identity: connectorIdentity
})
const connectorFieldsErrorMessage = computed(() => (
  connectorFieldsError.value
    ? extractApiErrorMessage(connectorFieldsError.value, '连接器凭据规则加载失败')
    : ''
))
const connectorFieldsUnavailable = computed(() => (
  props.isGoogleOAuth
  && !connectorFieldsLoading.value
  && !connectorFieldsLoaded.value
  && !connectorFieldsError.value
))
const connectorFieldsUnavailableMessage = computed(() => (
  connectorFieldsUnavailable.value ? '未找到当前连接器，无法确定凭据字段的必填规则与可选值' : ''
))
const clientIDField = computed(() => connectorCredentialField(connectorFields.value, 'client_id'))
const clientSecretField = computed(() => connectorCredentialField(connectorFields.value, 'client_secret'))
const projectIDField = computed(() => connectorCredentialField(connectorFields.value, 'project_id'))
const tierIDField = computed(() => connectorCredentialField(connectorFields.value, 'tier_id'))
const credentialContext = computed<Record<string, string>>(() => ({
  oauthType: props.form.oauthType,
  oauthMode: props.form.oauthMode
}))
const geminiRequiresClientCredentials = computed(() => Boolean(clientIDField.value || clientSecretField.value))
const geminiSupportsProjectId = computed(() => Boolean(projectIDField.value))
const geminiSupportsTierId = computed(() => Boolean(tierIDField.value))
const clientIDRequired = computed(() => connectorCredentialFieldRequired(clientIDField.value, credentialContext.value))
const clientSecretRequired = computed(() => connectorCredentialFieldRequired(clientSecretField.value, credentialContext.value))
const geminiProjectIdRequired = computed(() => connectorCredentialFieldRequired(projectIDField.value, credentialContext.value))
const geminiProjectIdPlaceholder = computed(() => geminiProjectIdRequired.value
  ? '必填，用于 Code Assist / Google One 请求'
  : '可选，留空由后端自动探测')
const geminiOAuthTypeOptions = computed(() => availableGeminiOAuthTypes.value.map((item) => ({
  label: item.label,
  value: item.oauthType
})))
const geminiProfileDefaultEndpointModes = computed(() => [...props.profileDefaultEndpointModes])
const geminiTierOptions = computed(() => connectorCredentialOptions(tierIDField.value).map((option) => ({
  label: option.label,
  value: option.value
})))
const geminiTierDefaultValue = computed(() => connectorCredentialDefaultValue(tierIDField.value))

function applyGeminiEndpointModes() {
  if (props.editing) return
  // 五域退役（AI账户上游接口能力设计 §3）：gemini native google_oauth 在媒体域
  // 建户时不声明接口能力，声明集播种仅服务对话域。
  if (props.capabilityDomain !== 'chat') return
  const capabilityModes = selectedGeminiCapability.value?.supportedEndpointModes ?? []
  const endpointModes = capabilityModes.length
    ? capabilityModes
    : props.form.oauthType === 'ai_studio'
      ? geminiProfileDefaultEndpointModes.value
      : []
  if (endpointModes.length) props.form.supportedEndpointModes = [...endpointModes]
}

watch([() => props.form.oauthType, connectorFields], () => {
  if (!connectorFieldsLoaded.value) return
  if (!geminiTierOptions.value.some((option) => option.value === props.form.tierId)) {
    props.form.tierId = geminiTierDefaultValue.value
  }
  applyGeminiEndpointModes()
})

async function loadGeminiCapabilities() {
  const requestId = ++geminiCapabilitiesRequestId
  if (!props.isGoogleOAuth) {
    geminiCapabilities.value = undefined
    return
  }
  const providerCode = props.form.providerCode
  const providerProtocolProfileId = props.form.providerProtocolProfileId
  const managementView = props.isManagementView
  const initialOAuthType = props.form.oauthType
  try {
    const capabilities = managementView
      ? await api.geminiOAuth.capabilities()
      : await api.myGeminiOAuth.capabilities()
    if (requestId !== geminiCapabilitiesRequestId
      || !props.isGoogleOAuth
      || props.form.providerCode !== providerCode
      || props.form.providerProtocolProfileId !== providerProtocolProfileId
      || props.isManagementView !== managementView) return
    geminiCapabilities.value = capabilities
    if (!capabilities.oauthTypes.some((item) => item.oauthType === props.form.oauthType)
      || (!props.editing && props.form.oauthType === initialOAuthType)) {
      props.form.oauthType = capabilities.defaultOAuthType
    }
    applyGeminiEndpointModes()
  } catch (error) {
    if (requestId !== geminiCapabilitiesRequestId
      || props.form.providerCode !== providerCode
      || props.form.providerProtocolProfileId !== providerProtocolProfileId
      || props.isManagementView !== managementView) return
    console.error(error)
    geminiCapabilities.value = undefined
    applyGeminiEndpointModes()
  }
}

watch(
  [
    () => props.isGoogleOAuth,
    () => props.form.providerCode,
    () => props.form.providerProtocolProfileId,
    () => props.isManagementView
  ],
  () => { void loadGeminiCapabilities() },
  { immediate: true }
)

defineEmits<{
  (event: 'copy-auth-url', value: string): void
  (event: 'generate-auth-url'): void
  (event: 'open-auth-url'): void
  (event: 'model-options-open', open: boolean): void
  (event: 'model-options-search', value: string): void
  (event: 'refresh-models'): void
}>()
</script>

<style scoped>
.form-section {
  padding: 0;
  border: 0;
  background: transparent;
}

.supported-models-label {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.supported-models-label .supported-models-refresh-button {
  margin-left: auto;
}

.supported-models-control {
  display: flex;
  width: 100%;
  min-width: 0;
  align-items: center;
  gap: 8px;
}

.supported-models-control :deep(.ant-select) {
  flex: 1;
  min-width: 0;
}

.supported-models-empty-hint {
  margin-top: 6px;
  color: rgba(0, 0, 0, 0.45);
  font-size: 12px;
  line-height: 1.5;
}

.supported-models-refresh-button {
  width: 24px;
  height: 24px;
  padding: 0;
  color: rgba(0, 0, 0, 0.55);
  border-radius: 6px;
}

.supported-models-refresh-button :deep(.anticon) {
  font-size: 13px;
}

.supported-models-help {
  color: rgba(0, 0, 0, 0.45);
  cursor: help;
}

:deep(.ant-form-item-label > label:has(.supported-models-label)) {
  width: 100%;
}

.oauth-actions {
  display: flex;
  width: 100%;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 12px;
  margin-bottom: 16px;
}

.oauth-mode-item {
  margin-bottom: 12px;
}

.oauth-flow-panel,
.oauth-token-panel {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.oauth-step-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
}

.oauth-step-card {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
  padding: 12px;
  border: 1px solid var(--juhe-border-strong);
  border-radius: 14px;
  background: var(--juhe-surface);
}

.oauth-step-card span {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  color: var(--juhe-accent);
  font-weight: 700;
  border-radius: 999px;
  background: var(--juhe-accent-soft);
}

.oauth-step-card div {
  display: flex;
  min-width: 0;
  flex-direction: column;
  gap: 2px;
}

.oauth-step-card strong {
  color: var(--juhe-fg);
  font-size: 13px;
}

.oauth-step-card small {
  overflow: hidden;
  color: var(--juhe-muted);
  font-size: 12px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.oauth-url-field,
.oauth-callback-field,
.oauth-token-field {
  margin-bottom: 0;
}

.form-help {
  margin-top: 4px;
  color: var(--juhe-muted);
  font-size: 12px;
}

.form-alert {
  border-radius: 12px;
}

@media (max-width: 992px) {
  .oauth-step-grid {
    grid-template-columns: 1fr;
  }
}
</style>
