import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

import { defaultAccountForm } from '../../views/accounts/accountFormDefaults'
import { statusAfterDraftTestSuccess } from '../../views/accounts/accountDraftTestStatus'
import { buildAccountSavePayload, buildAccountUpdatePayload } from '../../views/accounts/accountSavePayload'

const form = defaultAccountForm('gpt', 'openai')
assert.equal(form.status, 'pending_test', '通用表单底层仍保留专用流程的待检查默认值')
assert.equal(statusAfterDraftTestSuccess('pending_test'), 'active', '草稿测试成功后必须将待检查预选为可调度')
assert.equal(statusAfterDraftTestSuccess('active'), 'active', '草稿测试成功不应改变已选可调度')
assert.equal(statusAfterDraftTestSuccess('disabled'), 'disabled', '草稿测试成功不得覆盖用户手动停用')

form.status = 'active'
form.statusSelectionExplicit = true
const updatePayload = buildAccountUpdatePayload(buildAccountSavePayload({
  accounts: [],
  form,
  errorPolicyRules: [],
  responseInspectionRules: []
}), true)
assert.equal(updatePayload.status, 'active', '编辑保存必须传递状态单选的可调度值')

const basicInfoSource = readFileSync(fileURLToPath(new URL('../../views/accounts/AccountBasicInfoSection.vue', import.meta.url)), 'utf8')
assert.match(basicInfoSource, /<a-form-item v-if="ordinaryChatForm"[^>]+label="启用账户">\s*<a-switch/, '普通对话创建只显示启停开关')
assert.match(basicInfoSource, /<a-form-item v-else class="dispatch-status-field" label="状态">/, '其他创建流程保留原有状态选项')
assert.doesNotMatch(basicInfoSource, /v-if="!editing"/, '编辑表单不得隐藏状态单选')

const testModalSource = readFileSync(fileURLToPath(new URL('../../views/accounts/useAccountTestModal.ts', import.meta.url)), 'utf8')
assert.match(testModalSource, /if \(run\.draftPayload\) options\.onDraftTestSuccess\?\.\(run\.draftPayload\)/, '草稿测试成功必须携带被测草稿通知表单更新状态选择')

const modalSource = readFileSync(fileURLToPath(new URL('../../views/accounts/AccountEditModal.vue', import.meta.url)), 'utf8')
assert.match(modalSource, /v-if="ordinaryChatForm"[^>]*account-enable-control[\s\S]*?<a-switch[\s\S]*?<a-segmented\s+v-else/, '编辑标题栏的启停开关与三态选择互斥')
const viewSource = readFileSync(fileURLToPath(new URL('../../views/accounts/AccountsView.vue', import.meta.url)), 'utf8')
assert.match(viewSource, /if \(!open \|\| editingId\.value \|\| cloningSourceId\.value[\s\S]*?form.status = ordinary \|\| !form.backgroundProbeEnabled \? 'active' : 'pending_test'/, '普通新建默认启用，编辑和克隆不改写已加载的状态')
assert.match(viewSource, /enabled === savedAccountEnabled\.value[\s\S]*?form\.statusSelectionExplicit = false/, '开关改回原值后不覆盖旧状态')
assert.match(viewSource, /onDraftTestSuccess: [^\n]+\n\s*if \(ordinaryChatForm.value\) return/, '普通对话草稿测试不修改启停或激活旧账户')

console.log('账户草稿测试状态回归通过，普通对话账户使用启停开关，专用表单保留原状态规则')
