<template>
  <section class="form-section credential-section" autocomplete="off">
    <a-form-item required>
      <template #label>
        <div class="api-key-label">
          <span>API Key</span>
          <a-popover placement="bottomLeft" trigger="hover">
            <template #content>
              <div class="api-key-help-content">
                <div><strong>填写</strong><span>粘贴该账户唯一的上游 API Key；创建时粘贴多把 Key（多行或逗号、分号分隔）可批量创建多个账户。</span></div>
                <div><strong>多 Key</strong><span>一个账户只绑一把 Key；有多把 Key 时请创建多个账户，放入同一分组即可实现轮换与故障转移。</span></div>
              </div>
            </template>
            <button type="button" class="api-key-help-button" aria-label="API Key 使用说明">
              <QuestionCircleOutlined />
            </button>
          </a-popover>
          <!-- 添加行入口（§5.1 录入形态，2026-12-10 用户裁决）：图标按钮贴标题
               最右，不占表单纵向空间；仅创建态多行录入显示。 -->
          <a-tooltip v-if="supportsBatchRows" title="添加 API Key">
            <button type="button" class="api-key-add-row" aria-label="添加 API Key" @click="addApiKeyRow">
              <PlusOutlined />
            </button>
          </a-tooltip>
        </div>
      </template>
      <!-- 创建态多行录入（多 key 退役设计 §5.1 录入形态，2026-12-10 用户裁决）：
           每把 Key 独占一行（明文可核对，2026-12-10 用户裁决：创建态不用密码
           掩码），行右侧删除（≥ 2 行可用），底部「添加」追加空行；内部聚合为
           单一 api_key 表单值（空白分隔），提交契约不变。编辑态仍为单个密码框
          （掩码防偷窥已保存的 Key；增删行仅指编辑态调度面，§8.1）。 -->
      <template v-if="supportsBatchRows">
        <div v-for="(_, index) in apiKeyRows" :key="rowKey(index)" class="api-key-row">
          <a-input
            v-model:value="apiKeyRows[index]"
            autocomplete="off"
            data-lpignore="true"
            data-1p-ignore="true"
            data-form-type="other"
            :placeholder="index === 0 ? '粘贴完整 API Key（多把 Key 可多行粘贴或逐行填写）' : '粘贴 API Key'"
            @paste="handleApiKeyPaste"
          />
          <button
            v-if="apiKeyRows.length >= 2"
            type="button"
            class="api-key-row-remove"
            :aria-label="`删除第 ${index + 1} 个 API Key`"
            @click="removeApiKeyRow(index)"
          >
            <DeleteOutlined />
          </button>
        </div>
      </template>
      <a-input-password
        v-else
        v-model:value="form.apiKey"
        autocomplete="new-password"
        data-lpignore="true"
        data-1p-ignore="true"
        data-form-type="other"
        placeholder="粘贴完整 API Key"
        @paste="handleApiKeyPaste"
      />
    </a-form-item>
    <!-- 父子账户一期创建关系（设计 §5.1/§13.1）：不在表单常驻展示；
         多 Key 提交确认时由保存流让用户选择“多账户”或“父子账户”。 -->
    <!-- 仅声明输入型形态的对话账户走连接测试，没有检查模型可占右列：支持协议与
         检查协议依次退化为 Base URL 上方的独立全宽行。五域协议不在此渲染——与
         对话域「支持协议」同位（支持模型下方独占一行，2026-12-02 走查修订）。 -->
    <AccountProtocolField
      v-if="connectionTest && form.capabilityDomain === 'chat'"
      :inert="baselineReadonly"
      :class="{ 'account-baseline-readonly': baselineReadonly }"
      :form="form"
      :editing="editing"
      :face-options="faceOptions"
      :domain-protocol-options="domainProtocolOptions"
      :domain-protocol-locked="domainProtocolLocked"
      :domain-protocol-loading="domainProtocolLoading"
      :domain-protocol-value="domainProtocolValue"
      @update-protocols="$emit('update-protocols', $event)"
      @select-domain-protocol="$emit('select-domain-protocol', $event)"
    />
    <AccountCheckProtocolField
      v-if="connectionTest"
      :inert="baselineReadonly"
      :class="{ 'account-baseline-readonly': baselineReadonly }"
      :form="form"
      :face-options="faceOptions"
      @update-test-protocol="$emit('update-test-protocol', $event)"
    />
    <!-- Base URL 属父基线共享字段（子账户编辑只读）：inert 阻断鼠标与键盘，值照常显示。 -->
    <a-form-item required :inert="baselineReadonly" :class="{ 'account-baseline-readonly': baselineReadonly }">
      <template #label>
        <span class="base-url-label">Base URL</span>
        <a-popover placement="bottomLeft" trigger="hover">
          <template #content>
            <div class="base-url-help-content">
              <template v-if="isGenericAccount">
                <div><strong>通用中转</strong><span>填写中转站站点根地址，例如 <code>{{ baseUrlPlaceholder }}</code>；系统按协议族自动派生连接版本根（OpenAI / Anthropic 追加 <code>/v1</code>，Gemini 追加 <code>/v1beta</code>）。</span></div>
              </template>
              <template v-else>
                <div v-if="baseUrlHelp.example"><strong>{{ baseUrlHelp.label }}</strong><span>填写该供应商的版本根地址，例如 <code>{{ baseUrlHelp.example }}</code>。</span></div>
                <div v-if="baseUrlHelp.note"><strong>注意</strong><span>{{ baseUrlHelp.note }}</span></div>
              </template>
              <div><strong>不要填写</strong><span>不要填写具体接口路径，例如 <code>/chat/completions</code>、<code>/responses</code>、<code>/messages</code> 或 <code>:generateContent</code>。</span></div>
            </div>
          </template>
          <button type="button" class="base-url-help-button" aria-label="Base URL 填写说明">
            <QuestionCircleOutlined />
          </button>
        </a-popover>
        <span v-if="isGenericAccount" class="base-url-inline-hint">站点根；系统按协议族自动补充 <code>/v1</code> 或 <code>/v1beta</code></span>
        <span v-else class="base-url-inline-hint">系统不会自动补充 <code>/v1</code> 或其他版本</span>
      </template>
      <a-input
        v-model:value="form.baseUrl"
        autocomplete="off"
        data-lpignore="true"
        data-1p-ignore="true"
        data-form-type="other"
        :placeholder="baseUrlPlaceholder"
        @paste="suggestAccountNameFromBaseUrlPaste"
        @change="suggestAccountNameFromBaseUrlChange"
      />
      <div v-if="baseUrlKeptByProtocolSwitch" class="base-url-kept-hint">
        已保留你填写的地址，请确认与所选协议匹配。
      </div>
    </a-form-item>
    <AccountNameField
      v-if="!editing"
      :form="form"
      hint="自动生成 · 跟随 Base URL"
      required
    />
    <!-- 支持模型属父基线共享字段（子账户编辑只读）：inert 阻断鼠标与键盘，值照常显示。 -->
    <a-form-item required :inert="baselineReadonly" :class="{ 'account-baseline-readonly': baselineReadonly }">
      <template #label>
        <!-- BUG-0385：本 FormItem 无 name（label 无 for），点击 label 行空白会按
             HTML 隐式激活规则转发给 label 内第一个 labelable 后代——恰好是右侧
             的「从上游同步」刷新按钮，点空白即误触发拉取模型。根容器拦截点击
             默认行为：空白/文字/帮助图标点击不再转发（刷新按钮自身 @click.stop
             不受影响）。 -->
        <div class="supported-models-label" @click.prevent>
          <span>支持模型</span>
          <a-tooltip :title="ordinaryChatForm
            ? '填写上游支持的模型。至少保留一个具体模型名，也可添加末尾带 * 的前缀规则，如 gpt-4*。'
            : '声明这个 Base URL 实际支持的上游模型，可输入精确模型名或末尾单星前缀通配（如 gpt-4*）；必须至少保留一个精确模型作为检查模型锚点，纯通配集合无法保存；模型映射右侧只能从这里选择。'">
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
        :single-line="ordinaryChatForm"
        :options="modelOptions"
        :loading="modelsLoading"
        :models-truncated="modelsTruncated"
        placeholder="选择或输入上游模型，支持末尾 * 前缀通配（如 gpt-4*）"
        @dropdown-visible-change="$emit('model-options-open', $event)"
        @search="$emit('model-options-search', $event)"
      />
      <div
        v-if="modelsSettled && !modelsLoading && modelOptions.length === 0 && (!ordinaryChatForm || !form.supportedModels.length)"
        class="supported-models-empty-hint"
      >
        当前能力域暂无可用目录模型，可直接输入上游模型名，支持末尾 * 前缀通配（如 gpt-4*）
      </div>
    </a-form-item>
    <!-- 协议字段独占一行，位于支持模型下方：对话域 = 支持协议；五域 = 上游协议
         单选（2026-12-02 走查修订：与对话域同一位置，不再夹在 API Key 与
         Base URL 之间）；检查协议随检查模型进入下方两列网格。 -->
    <AccountProtocolField
      v-if="!connectionTest || form.capabilityDomain !== 'chat'"
      :inert="baselineReadonly"
      :class="{ 'account-baseline-readonly': baselineReadonly }"
      :form="form"
      :editing="editing"
      :face-options="faceOptions"
      :domain-protocol-options="domainProtocolOptions"
      :domain-protocol-locked="domainProtocolLocked"
      :domain-protocol-loading="domainProtocolLoading"
      :domain-protocol-value="domainProtocolValue"
      @update-protocols="$emit('update-protocols', $event)"
      @select-domain-protocol="$emit('select-domain-protocol', $event)"
    />
    <div v-if="!connectionTest && !ordinaryChatForm" class="health-check-config-grid">
      <AccountHealthCheckModelField
        :form="form"
        :model-options="modelOptions"
        :models-loading="modelsLoading"
        :protocol-code="protocolCode"
        :protocol-version="protocolVersion"
        :inert="baselineReadonly"
        :class="{ 'account-baseline-readonly': baselineReadonly }"
      />
      <AccountCheckProtocolField
        :form="form"
        :face-options="faceOptions"
        :inert="baselineReadonly"
        :class="{ 'account-baseline-readonly': baselineReadonly }"
        @update-test-protocol="$emit('update-test-protocol', $event)"
      />
    </div>
  </section>
</template>

<script setup lang="ts">
import { DeleteOutlined, PlusOutlined, QuestionCircleOutlined, SyncOutlined } from '@ant-design/icons-vue'
import { computed, inject, ref, watch } from 'vue'

import { message } from '@/lib/antd'

import { ACCOUNT_BASELINE_READONLY_KEY } from './accountBaselineReadonly'
import {
  extractApiKeysFromText
} from './apiKeyPaste'
import type { AccountFormModel } from './accountFormTypes'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import { followBaseUrlAccountName } from './accountNameSuggestion'
import { accountUsesConnectionTest } from './accountCapabilityDomains'
import AccountHealthCheckModelField from './AccountHealthCheckModelField.vue'
import AccountCheckProtocolField from './AccountCheckProtocolField.vue'
import AccountNameField from './AccountNameField.vue'
import AccountProtocolField from './AccountProtocolField.vue'
import type { AccountChatProtocolFaceOption, AccountDomainProtocolOption } from './accountProtocolFaces'
import AccountSupportedModelsSelect from './AccountSupportedModelsSelect.vue'

const props = withDefaults(defineProps<{
  /** 当前入口是否支持批量创建（管理面新建、非克隆态）；不支持时多 Key 粘贴仅提示。 */
  batchCreateSupported?: boolean
  ordinaryChatForm: boolean
  baseUrlPlaceholder: string
  editing: boolean
  form: AccountFormModel
  modelOptions: AccountModelSelectOption[]
  modelSyncing?: boolean
  modelsLoading: boolean
  /** 模型候选已完成一次取数（加载成功或失败）；用于域内空目录提示。 */
  modelsSettled?: boolean
  /** 最近一次浏览取数命中 50 条窗口时在下拉面板底部提示可搜索。 */
  modelsTruncated?: boolean
  protocolCode?: string
  protocolVersion?: string
  /** 当前选择的上游供应商代码（anthropic/gpt/glm 等），决定 Base URL 帮助展示哪家供应商的说明。 */
  providerCode?: string
  /** 支持协议候选（通用中转 = 四项并集；厂商账户限当前档案声明面）。 */
  faceOptions: AccountChatProtocolFaceOption[]
  /** 五域协议候选（connector-options domainProtocol 投影，通用中转代表固定首位）。 */
  domainProtocolOptions?: AccountDomainProtocolOption[]
  /** 五域协议锁定：编辑态或唯一候选。 */
  domainProtocolLocked?: boolean
  /** 五域协议候选装载态：区分「加载中」与「暂无可选」。 */
  domainProtocolLoading?: boolean
  /** 当前档案在五域解析出的上游协议 code；空值显示「协议未知」。 */
  domainProtocolValue?: string
  /** 厂商原生协议间切换保留了手填 Base URL 时的确认提示。 */
  baseUrlKeptByProtocolSwitch?: boolean
  title: string
}>(), {
  batchCreateSupported: false,
  domainProtocolOptions: () => [],
  domainProtocolLocked: false,
  domainProtocolLoading: false,
  domainProtocolValue: '',
  baseUrlKeptByProtocolSwitch: false
})

defineEmits<{
  (event: 'model-options-open', open: boolean): void
  (event: 'model-options-search', value: string): void
  (event: 'refresh-models'): void
  (event: 'update-protocols', protocols: string[]): void
  (event: 'update-test-protocol', face: string): void
  (event: 'select-domain-protocol', code: string): void
}>()

// 子账户编辑（父基线只读）注入：Base URL、支持模型、支持协议、检查协议与检查模型
// 属父基线共享字段，由父账户编辑统一维护；API Key 与其余专属字段不受影响。
// 弹窗未进入子账户编辑形态时未 provide，缺省 false，行为与现状一致。
const baselineReadonly = inject(ACCOUNT_BASELINE_READONLY_KEY, ref(false))

// Base URL 帮助只展示当前供应商相关的填写说明（示例取该供应商的默认 Base URL），
// 避免所有供应商共用一份大而全的说明。
const providerLabelByCode: Record<string, string> = {
  anthropic: 'Anthropic',
  gpt: 'GPT',
  xai: 'xAI / Grok',
  deepseek: 'DeepSeek',
  glm: '智谱 GLM',
  gemini: 'Google Gemini',
  minimax: 'MiniMax',
  volcengine: '火山引擎',
  qwen: '通义千问'
}
const providerBaseUrlNote: Record<string, string> = {
  anthropic: '使用中转/代理地址时同样要带版本根，例如 https://example.com/v1。',
  deepseek: 'Anthropic 兼容形态的版本根为 /anthropic/v1。',
  glm: 'GLM Coding 的 Anthropic 形态版本根为 /api/anthropic/v1。',
  gemini: 'Gemini OpenAI 兼容形态的版本根为 /v1beta/openai。',
  qwen: '按能力域填服务根版本根：对话/向量档 https://dashscope.aliyuncs.com/compatible-mode/v1，重排/视频/音频档 https://dashscope.aliyuncs.com/api/v1。'
}
const normalizedProviderCode = computed(() => (props.providerCode || '').trim().toLowerCase())
const isGenericAccount = computed(() => normalizedProviderCode.value === 'generic')
const baseUrlHelp = computed(() => ({
  label: providerLabelByCode[normalizedProviderCode.value] || '',
  example: props.baseUrlPlaceholder,
  note: providerBaseUrlNote[normalizedProviderCode.value] || ''
}))

// 连接测试账户（媒体域与输入型 chat 账户）不渲染「检查模型/检查请求形态」：
// 测试只验证凭证与上游可达性，健康三件套由后端派生。
const connectionTest = computed(() =>
  accountUsesConnectionTest(props.form.capabilityDomain, props.form.supportedEndpointModes))

// 创建态多行录入（多 key 退役设计 §5.1 录入形态，2026-12-10 用户裁决）：
// apiKeyRows 是创建态的唯一编辑源——每把 Key 一行，深度 watch 聚合写回单一
// form.apiKey（空白分隔，trim 后滤空行）；外部来源（克隆/重置装载、粘贴展开）
// 经 syncRowsFromForm 重拆。批量「将创建 N 个账户」提示收敛到提交确认框
// （save flow，§5.1 告知条款 2026-12-10 修订），表单内不常驻预览卡片。
const apiKeyRows = ref<string[]>([''])

function syncRowsFromForm(): void {
  const keys = props.form.apiKey.split(/\s+/).filter(Boolean)
  apiKeyRows.value = keys.length ? keys : ['']
}

function rowsToFormValue(): string {
  return apiKeyRows.value.map((row) => row.trim()).filter(Boolean).join(' ')
}

watch(apiKeyRows, () => {
  props.form.apiKey = rowsToFormValue()
}, { deep: true })

// 克隆/重置等外部装载走 form.apiKey 直接赋值：与当前行的聚合值不一致时重拆行。
watch(() => props.form.apiKey, (value) => {
  if (value !== rowsToFormValue()) syncRowsFromForm()
})

const supportsBatchRows = computed(() => props.batchCreateSupported && !props.editing)

let apiKeyRowSeed = 0
function rowKey(index: number): number {
  // v-for key 需要稳定且不与值挂钩：行序号 + 装载代次避免重拆后复用错位。
  return apiKeyRowSeed * 100 + index
}

function addApiKeyRow(): void {
  apiKeyRowSeed += 1
  apiKeyRows.value.push('')
}

function removeApiKeyRow(index: number): void {
  if (apiKeyRows.value.length <= 1) return
  apiKeyRowSeed += 1
  apiKeyRows.value.splice(index, 1)
}

function handleApiKeyPaste(event: ClipboardEvent): void {
  const text = event.clipboardData?.getData('text') ?? ''
  const keys = extractApiKeysFromText(text)
  if (keys.length <= 1) return
  if (props.editing) {
    event.preventDefault()
    message.warning('检测到多个 Key：请使用批量创建；编辑仅支持单 Key')
    return
  }
  if (!props.batchCreateSupported) {
    event.preventDefault()
    message.warning('检测到多个 Key：当前入口仅支持单个账户创建，请只保留一把 API Key')
    return
  }
  // 批量创建入口：识别到多把 Key 时展开为每行一把供核对（password 型单行
  // input 会剥换行，2026-12-10 dev 用户实测，故以行拆分代替换行回填）；
  // 提交时由保存流改走整批原子创建，并在提交前弹确认框列出编号名（§5.1）。
  event.preventDefault()
  apiKeyRows.value = keys
}

function suggestAccountNameFromBaseUrlPaste(event: ClipboardEvent): void {
  applyAccountNameFromBaseUrl(event.clipboardData?.getData('text') ?? '')
}

function suggestAccountNameFromBaseUrlChange(event: Event): void {
  applyAccountNameFromBaseUrl((event.target as HTMLInputElement | null)?.value ?? '')
}

// 名称跟随 Base URL：空名生成「域名-随机后缀」默认名；仍是自动默认名时只换域名、保留后缀；
// 用户已手动命名则不覆盖。粘贴与键入同样跟随。
function applyAccountNameFromBaseUrl(value: string): void {
  const suggested = followBaseUrlAccountName(props.form.name, value)
  if (suggested) props.form.name = suggested
}

// 行输入是组件内交互，不走 props 初始化；挂载即按当前 form 值拆行（编辑态
// 不渲染行，此处仅创建态生效）。
syncRowsFromForm()

</script>

<style scoped>
.form-section {
  padding: 0;
  border: 0;
  background: transparent;
}

.credential-section {
  padding-top: 2px;
}

.api-key-label {
  display: flex;
  width: 100%;
  gap: 12px;
  align-items: center;
}

.api-key-help-button {
  display: inline-flex;
  width: 24px;
  height: 24px;
  align-items: center;
  justify-content: center;
  margin-inline-start: 2px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--juhe-muted);
  cursor: pointer;
}

.api-key-help-button:hover,
.api-key-help-button:focus-visible {
  color: var(--juhe-accent);
  outline: none;
}

.api-key-help-content {
  width: min(420px, calc(100vw - 48px));
  display: grid;
  gap: 8px;
  color: var(--juhe-fg-soft);
  font-size: 12px;
  line-height: 1.55;
}

.api-key-help-content > div {
  display: grid;
  grid-template-columns: 42px minmax(0, 1fr);
  gap: 8px;
}

.api-key-help-content strong {
  color: var(--juhe-fg);
  font-weight: 600;
}

/* 创建态多行录入（§5.1 录入形态）：行内密码框 + 行右删除、底部添加。 */
.api-key-row {
  display: flex;
  align-items: center;
  gap: 6px;
}

.api-key-row + .api-key-row {
  margin-top: 8px;
}

.api-key-row > :first-child {
  flex: 1 1 auto;
  min-width: 0;
}

.api-key-row-remove {
  display: inline-flex;
  width: 28px;
  height: 28px;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  padding: 0;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--juhe-muted);
  cursor: pointer;
}

.api-key-row-remove:hover,
.api-key-row-remove:focus-visible {
  color: var(--juhe-danger);
  outline: none;
}

.api-key-add-row {
  display: inline-flex;
  width: 24px;
  height: 24px;
  align-items: center;
  justify-content: center;
  margin-inline-start: auto;
  padding: 0;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--juhe-muted);
  font-size: 14px;
  cursor: pointer;
}

.api-key-add-row:hover,
.api-key-add-row:focus-visible {
  color: var(--juhe-accent);
  background: var(--juhe-surface-soft);
  outline: none;
}

.base-url-label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.base-url-inline-hint {
  margin-inline-start: 8px;
  color: var(--juhe-muted);
  font-size: 12px;
  font-weight: 400;
}

.base-url-inline-hint code {
  padding: 1px 4px;
  border-radius: 3px;
  background: var(--juhe-surface-soft);
  color: var(--juhe-fg-soft);
  font-size: 11px;
}

.base-url-kept-hint {
  margin-top: 6px;
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 1.5;
}

.base-url-help-button {
  display: inline-flex;
  width: 20px;
  height: 20px;
  align-items: center;
  justify-content: center;
  margin-inline-start: 4px;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--juhe-muted);
  cursor: help;
}

.base-url-help-button:hover,
.base-url-help-button:focus-visible {
  color: var(--juhe-accent);
  outline: none;
}

.base-url-help-content {
  width: min(440px, calc(100vw - 48px));
  display: grid;
  gap: 8px;
  color: var(--juhe-fg-soft);
  font-size: 12px;
  line-height: 1.55;
}

.base-url-help-content > div {
  display: grid;
  grid-template-columns: 56px minmax(0, 1fr);
  gap: 8px;
}

.base-url-help-content strong {
  color: var(--juhe-fg);
  font-weight: 600;
}

.base-url-help-content code {
  padding: 1px 4px;
  border-radius: 3px;
  background: var(--juhe-surface-soft);
  color: var(--juhe-fg-soft);
  font-size: 11px;
}

.health-check-config-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
}

@media (max-width: 768px) {
  .health-check-config-grid {
    grid-template-columns: minmax(0, 1fr);
  }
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
  color: var(--juhe-muted);
  font-size: 12px;
  line-height: 1.5;
}

.supported-models-refresh-button {
  width: 24px;
  height: 24px;
  padding: 0;
  color: var(--juhe-muted);
  border-radius: 6px;
}

.supported-models-refresh-button :deep(.anticon) {
  font-size: 13px;
}

.supported-models-help {
  color: var(--juhe-muted);
  cursor: help;
}

:deep(.ant-form-item-label > label:has(.supported-models-label)) {
  width: 100%;
}

:deep(.ant-form-item-label > label:has(.api-key-label)) {
  width: 100%;
}
</style>
