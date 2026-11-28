<template>
  <a-modal
    v-model:open="open"
    :title="`重新授权 ${providerName} OAuth`"
    width="760px"
    :confirm-loading="saving"
    :ok-button-props="{ disabled: reauthorizeBlocked }"
    ok-text="更新授权"
    cancel-text="取消"
    @ok="$emit('save')"
    @cancel="$emit('cancel')"
  >
    <a-form layout="vertical" class="reauthorize-form">
      <a-alert
        v-if="account"
        class="form-alert"
        type="info"
        show-icon
        :message="`当前账户：${account.name}`"
        description="重新授权只会覆盖该账户的 OAuth Token，不会修改名称、分组、代理、并发或错误策略。"
      />

      <AccountOAuthAuthorizePanel
        :auth-loading="authLoading"
        :auth-result="authResult"
        :form="form"
        :oauth-mode-options="oauthModeOptions"
        :manual-alert-message="manualAlertMessage"
        :manual-authorize-step-text="manualAuthorizeStepText"
        :refresh-token-alert-message="refreshTokenAlertMessage"
        @copy-auth-url="$emit('copy-auth-url', $event)"
        @generate-auth-url="$emit('generate-auth-url')"
        @open-auth-url="$emit('open-auth-url')"
      >
        <template #credentials>
          <template v-if="providerKind === 'gemini'">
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
              description="未找到当前账户的连接器，无法确定凭据字段的必填规则与可选值"
            />
            <a-form-item label="OAuth 类型">
              <a-segmented v-model:value="form.oauthType" :options="geminiOAuthTypeOptions" block />
            </a-form-item>
            <a-form-item v-if="geminiSupportsTierId" label="额度层级">
              <a-select v-model:value="form.tierId" :options="geminiTierOptions" />
            </a-form-item>
            <a-form-item v-if="geminiSupportsProjectId" label="GCP Project ID" :required="geminiProjectIdRequired">
              <a-input v-model:value="form.projectId" :placeholder="geminiProjectIdRequired ? '必填，用于 Code Assist / Google One 请求' : '可选，留空由后端自动探测'" />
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
          <a-form-item v-else-if="providerKind === 'openai' && form.oauthMode === 'refresh_token'" label="Client ID">
            <a-input v-model:value="form.googleClientId" autocomplete="off" placeholder="可选；留空沿用当前 Codex Client ID" />
          </a-form-item>
        </template>
      </AccountOAuthAuthorizePanel>
    </a-form>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, watch } from 'vue'
import type { AccountListItem, OAuthAuthURLResult } from '@/types/domain'
import { extractApiErrorMessage } from '@/shared/apiError'
import AccountOAuthAuthorizePanel from './AccountOAuthAuthorizePanel.vue'
import type { AccountOAuthAuthorizeForm } from './accountFormTypes'
import { managedOAuthProviderKind } from './accountProviderCapabilities'
import {
  connectorCredentialDefaultValue,
  connectorCredentialField,
  connectorCredentialFieldRequired,
  connectorCredentialOptions
} from './accountConnectorCredentialFields'
import { useConnectorCredentialFields } from './useConnectorCredentialFields'

const open = defineModel<boolean>('open', { required: true })

const props = defineProps<{
  account?: AccountListItem
  authLoading: boolean
  authResult?: OAuthAuthURLResult
  form: AccountOAuthAuthorizeForm
  isManagementView: boolean
  saving: boolean
}>()

const providerKind = computed(() => managedOAuthProviderKind({ profile: props.account }))
const providerName = computed(() => {
  if (providerKind.value === 'anthropic') return 'Anthropic'
  if (providerKind.value === 'gemini') return 'Gemini'
  if (providerKind.value === 'grok') return 'Grok'
  return 'OpenAI'
})
const manualAuthorizeStepText = computed(() => {
  if (providerKind.value === 'anthropic') return '登录 Claude 并允许跳转'
  if (providerKind.value === 'gemini') return '登录 Google 并允许访问'
  if (providerKind.value === 'grok') return '登录 xAI 并复制页面显示的授权代码'
  return '登录 OpenAI 并允许跳转'
})
const manualAlertMessage = computed(() => {
  if (providerKind.value === 'grok') {
    return 'xAI 授权页面会直接显示一串授权代码：复制这串代码粘贴提交（不是网址），即可覆盖当前账户的 Grok OAuth Token；若浏览器跳转到本地回调地址，也可粘贴地址栏完整 URL。'
  }
  return `授权完成后复制浏览器地址栏完整回调 URL，提交后会覆盖当前账户的 ${providerName.value} OAuth Token。`
})
const refreshTokenAlertMessage = computed(() => `已有新的 ${providerName.value} Refresh Token 时可直接粘贴，后端会换取 Access Token 并覆盖当前账户的 OAuth Token。`)

const oauthModeOptions = computed(() => {
  return [
    { label: '官方 OAuth', value: 'manual' as const },
    { label: '粘贴 Refresh Token', value: 'refresh_token' as const }
  ]
})

const geminiOAuthTypes = [
  { label: 'Code Assist', value: 'code_assist' as const },
  { label: 'Google One', value: 'google_one' as const },
  { label: 'AI Studio', value: 'ai_studio' as const }
]
const geminiOAuthTypeOptions = geminiOAuthTypes.map(({ label, value }) => ({ label, value }))

// 凭据字段条件（project 必填、tier 枚举、ai_studio client 凭据）只读
// connector-options 投影，与创建向导共用同一判定。
const connectorIdentity = () => ({
  vendorCode: props.account?.providerCode ?? '',
  accountType: props.account?.type ?? 'google_oauth',
  oauthType: props.form.oauthType,
  profileId: props.account?.providerProtocolProfileId ?? ''
})
const { fields: connectorFields, loaded: connectorFieldsLoaded, loading: connectorFieldsLoading, error: connectorFieldsError, retry: retryConnectorFields } = useConnectorCredentialFields({
  domain: () => props.account?.capabilityDomain ?? 'chat',
  enabled: () => providerKind.value === 'gemini',
  identityKey: () => [
    props.account?.id ?? '',
    props.form.oauthType,
    props.account?.providerProtocolProfileId ?? ''
  ].join('\n'),
  identity: connectorIdentity
})
const connectorFieldsErrorMessage = computed(() => (
  connectorFieldsError.value
    ? extractApiErrorMessage(connectorFieldsError.value, '连接器凭据规则加载失败')
    : ''
))
const connectorFieldsUnavailable = computed(() => (
  providerKind.value === 'gemini'
  && !connectorFieldsLoading.value
  && !connectorFieldsLoaded.value
  && !connectorFieldsError.value
))
const reauthorizeBlocked = computed(() => (
  providerKind.value === 'gemini' && !connectorFieldsLoaded.value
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
const geminiTierOptions = computed(() => connectorCredentialOptions(tierIDField.value).map((option) => ({
  label: option.label,
  value: option.value
})))

watch([open, () => props.form.oauthType, connectorFields], () => {
  if (!open.value || !connectorFieldsLoaded.value) return
  if (!geminiTierOptions.value.some((option) => option.value === props.form.tierId)) {
    props.form.tierId = connectorCredentialDefaultValue(tierIDField.value)
  }
})

defineEmits<{
  (event: 'cancel'): void
  (event: 'copy-auth-url', value: string): void
  (event: 'generate-auth-url'): void
  (event: 'open-auth-url'): void
  (event: 'save'): void
}>()
</script>

<style scoped>
.reauthorize-form {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.form-alert {
  border-radius: 12px;
}
</style>
