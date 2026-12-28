import { onBeforeUnmount, reactive, ref, shallowRef, watch, type ComputedRef } from 'vue'

import { message } from '@/lib/antd'
import type { AccountDraftTestPayload, AccountTestPayload } from '@/api/client'
import type {
  AccountListItem,
  AccountSupportedEndpointMode,
  AccountTestResult,
  AccountTestTask
} from '@/types/domain'
import {
  type AccountTestForm,
  accountTestSuccessMessage,
  buildAccountTestPayload,
  failedAccountTestResult,
  stoppedAccountTestMessage
} from './accountTestFlow'
import { isAuthorizedAccount } from './accountFormatters'
import { accountOperationScopeParams } from './accountOperationScope'
import { authorizedAccountUnavailableText, canTestAccount } from './accountRules'
import {
  type AccountTestDraftMode,
  cancelAccountTestSession as cancelAccountTestSessionRequest,
  cancelAccountTestTask as cancelAccountTestTaskRequest,
  completeAccountTestSession as completeAccountTestSessionRequest,
  createAccountTestSession as createAccountTestSessionRequest,
  fetchAccountTestTask as fetchAccountTestTaskRequest,
  heartbeatAccountTestSession as heartbeatAccountTestSessionRequest,
  submitAccountTestTask
} from './accountTestSessionClient'
import { isAbortError } from './accountTestTaskHelpers'
import { useAccountTestModels } from './useAccountTestModels'
import { chatDraftTargets, chatTestDraftForFace, type ChatDraftTargets, type ChatTestSelection } from './accountChatDraftTest'
import type { AccountModelSelectOption } from './accountEditFormPayload'
import { waitForAccountTestResult } from './accountTestTaskPolling'
import { isGatewayTestableAccountProfile } from './accountProviderCapabilities'
import { accountTestEndpointModesForAccount } from './accountEndpointModes'
import { testKindForAccount } from './accountCapabilityDomains'
import {
  clearAccountTestRunSession as clearStoredAccountTestRunSession,
  readAccountTestRunSession,
  writeAccountTestRunSession
} from './accountTestRunSession'

interface UseAccountTestModalOptions {
  chatDraftForm?: ComputedRef<{ key: string; catalog: AccountModelSelectOption[] } | undefined>
  accountScopeParams: ComputedRef<{ systemAccountId: string } | undefined>
  isManagementView: ComputedRef<boolean>
  onDraftTestSuccess?: (draftPayload: AccountDraftTestPayload['account']) => void
}

const accountTestSessionHeartbeatIntervalMs = 5000

interface AccountTestRunContext {
  account: AccountListItem
  controller: AbortController
  detached: boolean
  draftMode?: AccountTestDraftMode
  draftPayload?: AccountDraftTestPayload['account']
  endpointMode: AccountSupportedEndpointMode
  endpointModes: AccountSupportedEndpointMode[]
  /** 本地首次观察到任务 running 的时刻（纯本地时钟域，供等待窗口与耗时显示使用） */
  observedRunningAtMs?: number
  model: string
  modelOptions: Array<{ label: string; value: string }>
  restorable: boolean
  scopeParams?: { systemAccountId: string }
  sessionId?: string
  task?: AccountTestTask
  result?: AccountTestResult
  stopRequested: boolean
  stoppedSessionId?: string
  stoppedTaskId?: string
  viewToken: number
  heartbeatTimer?: number
}

export function useAccountTestModal(options: UseAccountTestModalOptions) {
  const testModalOpen = ref(false)
  const testRunning = ref(false)
  const testingAccount = ref<AccountListItem>()
  const activeSingleTestTask = ref<AccountTestTask>()
  const activeRunObservedRunningAtMs = ref<number>()
  const testResult = ref<AccountTestResult>()
  const draftTestingAccountPayload = ref<AccountDraftTestPayload['account']>()
  const draftTestMode = ref<AccountTestDraftMode>()
  const chatTargets = shallowRef<ChatDraftTargets>()
  let lastChatSelection: ChatTestSelection | undefined
  watch(() => options.chatDraftForm?.value?.key, () => { lastChatSelection = undefined })
  const testForm = reactive<AccountTestForm>({ model: '', testEndpointMode: 'account_default' })
  watch(testForm, ({ model, testEndpointMode }) => {
    if (!testModalOpen.value || !chatTargets.value || testEndpointMode === 'account_default') return
    if (draftTestingAccountPayload.value) {
      lastChatSelection = { model, mode: testEndpointMode, catalogOnly: !chatTargets.value.models.includes(model) }
    }
    testResult.value = undefined
    activeSingleTestTask.value = undefined
  })
  const {
    initializeDraftTestOptions,
    initializeSavedAccountTestOptions,
    loadDraftTestModelOptions,
    loadTestModelOptions,
    resetTestModels,
    restoreTestSelection,
    testEndpointModes,
    testKind,
    testModelOptions,
    testModelOptionsTruncated,
    testModelsError,
    testModelsLoading,
    testModelsReady,
    updateSelectableTestModel
  } = useAccountTestModels({
    accountScopeParams: options.accountScopeParams,
    isManagementView: options.isManagementView,
    testForm
  })

  let activeTestRun: AccountTestRunContext | undefined
  let testViewToken = 0
  let modelSearchTimer: ReturnType<typeof setTimeout> | undefined
  let pendingModelSearchResolve: (() => void) | undefined

  async function openTestModal(account: AccountListItem): Promise<void> {
    if (restoreStoppingAccountTestRun(account)) return
    if (!canTestAccount(account)) {
      if (!isGatewayTestableAccountProfile(account)) {
        message.warning('账户协议档案未识别，暂时无法测试')
      } else if (isAuthorizedAccount(account) && !account.boundGroupId) {
        message.warning('请先把授权账户绑定到你的分组')
      } else if (isAuthorizedAccount(account)) {
        message.warning(authorizedAccountUnavailableText(account) ?? '当前授权账户不能测试')
      } else {
        message.warning('当前账户不能测试')
      }
      return
    }

    const viewToken = beginTestView(account)
    chatTargets.value = initializeSavedAccountTestOptions(
      account,
      account.healthCheckModel,
      account.healthCheckEndpointMode
    )
    testModalOpen.value = true
    // 列表账户可能没有保存的检查模型。打开手动测试时直接加载候选，
    // 由模型选项接口按顺序选中第一个可测试模型，避免弹窗初始为空。
    if (testKind.value !== 'connection' && !chatTargets.value && !testForm.model.trim()) {
      void loadAccountTestModelOptionsNow(account, '')
    }
    void restoreSavedAccountTestRun(account, viewToken)
  }

  function openDraftTestModal(
    account: AccountListItem,
    draftPayload: AccountDraftTestPayload['account'],
    fixedHealthCheckModel: string,
    fixedEndpointModes?: AccountSupportedEndpointMode[]
  ): void {
    openFixedDraftTestModal(account, draftPayload, fixedHealthCheckModel, 'create', fixedEndpointModes)
  }

  function openSavedDraftTestModal(
    account: AccountListItem,
    draftPayload: AccountDraftTestPayload['account'],
    fixedHealthCheckModel: string,
    fixedEndpointModes?: AccountSupportedEndpointMode[]
  ): void {
    openFixedDraftTestModal(account, draftPayload, fixedHealthCheckModel, 'saved', fixedEndpointModes)
  }

  function openFixedDraftTestModal(
    account: AccountListItem,
    draftPayload: AccountDraftTestPayload['account'],
    fixedHealthCheckModel: string,
    mode: AccountTestDraftMode,
    fixedEndpointModes?: AccountSupportedEndpointMode[]
  ): void {
    if (restoreStoppingAccountTestRun(account)) return
    if (!isGatewayTestableAccountProfile(account)) {
      message.warning('账户协议档案未识别，暂时无法测试')
      return
    }
    const form = options.chatDraftForm?.value
    const chat = form && chatDraftTargets(draftPayload, form.catalog, lastChatSelection)
    if (chat && (!chat.model || !chat.mode)) {
      message.warning('请先选择具体的支持模型和可测试的协议')
      return
    }
    const model = chat?.model ?? fixedHealthCheckModel.trim()
    const resolvedEndpointModes = chat?.option(model).testEndpointModes
      ?? fixedEndpointModes ?? accountTestEndpointModesForAccount(account, draftPayload)
    const draftTestKind = testKindForAccount(account.capabilityDomain, resolvedEndpointModes)
    if (!model && draftTestKind === 'model') {
      message.warning('请先选择检查模型')
      return
    }
    beginTestView(account)
    chatTargets.value = chat
    draftTestingAccountPayload.value = draftPayload
    draftTestMode.value = mode
    initializeDraftTestOptions(
      account,
      draftPayload,
      model,
      resolvedEndpointModes,
      mode,
      chat
    )
    testModalOpen.value = true
    if (!chat && testKind.value !== 'connection') {
      void loadAccountTestModelOptionsNow(account, '')
    }
  }

  async function runAccountTest(): Promise<void> {
    const account = testingAccount.value
    const draftTestActive = Boolean(draftTestingAccountPayload.value)
    const connectionTest = testKind.value === 'connection'
    if (
      !account
      || testRunning.value
      || !testModelsReady.value
      || (!connectionTest && !draftTestActive && (testModelsLoading.value || Boolean(testModelsError.value)))
      || (!connectionTest && (!testForm.model.trim() || testForm.testEndpointMode === 'account_default'))
    ) {
      return
    }

    const viewToken = testViewToken
    let draftPayload = draftTestingAccountPayload.value
    if (chatTargets.value && draftPayload) {
      if (testForm.testEndpointMode === 'account_default') return
      const face = chatTargets.value.faces.get(testForm.testEndpointMode)
      if (!face) return
      draftPayload = chatTestDraftForFace(draftPayload, face)
    }
    const activeDraftMode = draftTestMode.value
    const startedAt = Date.now()
    const payload = buildAccountTestPayload({
      model: testForm.model,
      testEndpointMode: testForm.testEndpointMode
    }, account, draftPayload, testKind.value)
    const endpointMode = payload.testEndpointMode ?? (account.healthCheckEndpointMode as AccountSupportedEndpointMode) ?? 'chat_json'
    if (!connectionTest && !payload.testEndpointMode) return
    if (chatTargets.value && !draftPayload) {
      // 列表重试后即使中途停止，也不能展示或复制上一次的结果。
      testResult.value = undefined
      activeSingleTestTask.value = undefined
    }
    const run = beginAccountTestRun({
      account,
      draftMode: activeDraftMode,
      draftPayload,
      endpointMode,
      endpointModes: [...testEndpointModes.value],
      model: payload.model ?? testForm.model,
      modelOptions: testModelOptions.value.map((option) => ({ ...option })),
      scopeParams: accountTestTaskScopeParams(account, activeDraftMode, draftPayload),
      viewToken
    })

    try {
      const session = await createAccountTestSession(run.scopeParams)
      run.sessionId = session.id
      if (run.stopRequested) {
        await cancelAccountTestRunBackend(run)
        return
      }
      if (run.detached) return
      startAccountTestSessionHeartbeat(run)

      const task = await submitAccountTest(run, payload)
      run.task = task
      persistAccountTestRunSession(run, true)
      if (isRunAttached(run)) {
        activeSingleTestTask.value = task
      }
      if (run.stopRequested) {
        await cancelAccountTestRunBackend(run)
        return
      }
      if (run.detached) return

      const result = await waitForSubmittedAccountTestResult(run, task, payload, startedAt)
      run.result = result
      if (!isRunAttached(run)) return
      testResult.value = result
      if (result.success) {
        if (run.draftPayload) options.onDraftTestSuccess?.(run.draftPayload)
        message.success(accountTestSuccessMessage(account, result))
      }
    } catch (error) {
      if (isAbortError(error)) {
        if (isRunAttached(run) && run.stopRequested) {
          message.info(stoppedAccountTestMessage(account))
        }
        return
      }
      console.error(error)
      if (!isRunAttached(run)) return
      const result = failedAccountTestResult({
        account,
        error,
        model: payload.model ?? '',
        testEndpointMode: payload.testEndpointMode ?? endpointMode,
        startedAt
      })
      run.result = result
      testResult.value = result
    } finally {
      await finishAccountTestRunLifecycle(run)
    }
  }

  async function loadAccountTestModelOptions(open: boolean, keyword = ''): Promise<void> {
    const account = testingAccount.value
    if (!open || !account) return
    // 列表预览已包含完整候选，由选择框本地搜索。
    if (chatTargets.value && !draftTestingAccountPayload.value) return
    const normalizedKeyword = keyword.trim()
    if (normalizedKeyword) {
      clearModelSearchTimer()
      await new Promise<void>((resolve) => {
        pendingModelSearchResolve = resolve
        modelSearchTimer = setTimeout(() => {
          modelSearchTimer = undefined
          pendingModelSearchResolve = undefined
          void loadAccountTestModelOptionsNow(account, normalizedKeyword).finally(resolve)
        }, 250)
      })
      return
    }
    clearModelSearchTimer()
    await loadAccountTestModelOptionsNow(account, '')
  }

  async function loadAccountTestModelOptionsNow(account: AccountListItem, keyword: string): Promise<void> {
    try {
      if (draftTestingAccountPayload.value) {
        await loadDraftTestModelOptions(keyword)
        return
      }
      await loadTestModelOptions(account, keyword)
    } catch (error) {
      if (isAbortError(error)) return
      console.error(error)
    }
  }

  function updateAccountTestModel(model: string): void {
    updateSelectableTestModel(model)
  }

  function terminateAttachedTestRun(notify: boolean): boolean {
    const run = activeTestRun
    if (!run || !isRunAttached(run)) return false
    run.stopRequested = true
    if (run.task?.status === 'queued' || run.task?.status === 'running') {
      run.task = {
        ...run.task,
        cancelRequested: true,
        message: '正在停止测试'
      }
      activeSingleTestTask.value = run.task
    }
    if (notify) {
      message.info('正在停止测试')
    }
    void cancelAccountTestRunBackend(run)
    return true
  }

  function stopAccountTest(): void {
    terminateAttachedTestRun(true)
  }

  function closeTestModal(): void {
    const stopping = terminateAttachedTestRun(true)
    if (!stopping) {
      detachCurrentTestView()
      nextTestViewToken()
      resetTestModels()
    }
    testModalOpen.value = false
    clearModelSearchTimer()
  }

  onBeforeUnmount(() => {
    clearModelSearchTimer()
    nextTestViewToken()
    resetTestModels()
    detachCurrentTestView()
  })

  function clearModelSearchTimer(): void {
    if (modelSearchTimer) {
      clearTimeout(modelSearchTimer)
      modelSearchTimer = undefined
    }
    pendingModelSearchResolve?.()
    pendingModelSearchResolve = undefined
  }

  function beginTestView(account: AccountListItem): number {
    const viewToken = nextTestViewToken()
    detachCurrentTestView()
    resetVisibleTestState()
    testingAccount.value = account
    return viewToken
  }

  function resetVisibleTestState(): void {
    resetTestModels()
    chatTargets.value = undefined
    activeSingleTestTask.value = undefined
    draftTestingAccountPayload.value = undefined
    draftTestMode.value = undefined
    testResult.value = undefined
    testRunning.value = false
  }

  function beginAccountTestRun(input: {
    account: AccountListItem
    draftMode?: AccountTestDraftMode
    draftPayload?: AccountDraftTestPayload['account']
    endpointMode: AccountSupportedEndpointMode
    endpointModes: AccountSupportedEndpointMode[]
    model: string
    modelOptions: Array<{ label: string; value: string }>
    scopeParams?: { systemAccountId: string }
    sessionId?: string
    task?: AccountTestTask
    viewToken: number
  }): AccountTestRunContext {
    const run: AccountTestRunContext = {
      account: input.account,
      controller: new AbortController(),
      detached: false,
      draftMode: input.draftMode,
      draftPayload: input.draftPayload,
      endpointMode: input.endpointMode,
      endpointModes: input.endpointModes,
      model: input.model,
      modelOptions: input.modelOptions,
      restorable: !input.draftPayload,
      scopeParams: input.scopeParams,
      sessionId: input.sessionId,
      task: input.task,
      stopRequested: Boolean(input.task?.cancelRequested),
      viewToken: input.viewToken
    }
    activeTestRun = run
    activeRunObservedRunningAtMs.value = undefined
    testRunning.value = true
    return run
  }

  async function restoreSavedAccountTestRun(account: AccountListItem, viewToken: number): Promise<void> {
    const snapshot = readAccountTestRunSession(options.isManagementView.value, account.id)
    if (
      !snapshot
      || !snapshot.running
      || !isCurrentTestView(viewToken, account.id)
      || activeTestRun
    ) {
      return
    }

    restoreTestSelection(snapshot.model, snapshot.testEndpointMode, snapshot.testEndpointModes)
    activeSingleTestTask.value = snapshot.activeTask
    testResult.value = snapshot.result
    const snapshotModelStillAvailable = testModelOptions.value.some((option) => option.value === snapshot.model)
    const run = beginAccountTestRun({
      account,
      endpointMode: snapshot.testEndpointMode === 'account_default'
        ? snapshot.testEndpointModes[0] ?? 'chat_sse'
        : snapshot.testEndpointMode,
      endpointModes: snapshotModelStillAvailable && testEndpointModes.value.length
        ? [...testEndpointModes.value]
        : [...snapshot.testEndpointModes],
      model: snapshot.model,
      modelOptions: snapshotModelStillAvailable
        ? testModelOptions.value.map((option) => ({ ...option }))
        : snapshot.modelOptions.map((option) => ({ ...option })),
      scopeParams: snapshot.scopeParams,
      sessionId: snapshot.sessionId,
      task: snapshot.activeTask,
      viewToken
    })
    const restoreStartedAt = Date.now()
    startAccountTestSessionHeartbeat(run)
    try {
      const latestTask = await fetchAccountTestTask(run, snapshot.activeTask.id)
      run.task = latestTask
      if (!isRunAttached(run)) return
      activeSingleTestTask.value = latestTask
      persistAccountTestRunSession(run, true)
      const payload = buildAccountTestPayload({
        model: snapshot.model,
        testEndpointMode: snapshot.testEndpointMode
      }, account, undefined, testKindForAccount(account.capabilityDomain, snapshot.testEndpointModes))
      const result = await waitForSubmittedAccountTestResult(run, latestTask, payload, restoreStartedAt)
      run.result = result
      if (!isRunAttached(run)) return
      testResult.value = result
      if (result.success) {
        message.success(accountTestSuccessMessage(account, result))
      }
    } catch (error) {
      if (isAbortError(error)) return
      console.error(error)
      if (isRunAttached(run)) {
        const result = failedAccountTestResult({
          account,
          error: new Error(`测试进度恢复中断，后台任务仍会继续执行：${error instanceof Error ? error.message : '未知错误'}`),
          model: snapshot.model,
          testEndpointMode: snapshot.testEndpointMode,
          startedAt: restoreStartedAt
        })
        run.result = result
        testResult.value = result
      }
    } finally {
      await finishAccountTestRunLifecycle(run)
    }
  }

  async function finishAccountTestRunLifecycle(run: AccountTestRunContext): Promise<void> {
    if (!run.detached && !run.stopRequested) {
      await completeAccountTestRunSession(run)
    }
    if (!run.detached && (!run.stopRequested || isAccountTestTaskTerminal(run.task))) {
      clearRunSessionSnapshot(run)
    }
    stopAccountTestSessionHeartbeat(run)
    finishAccountTestRun(run)
  }

  function detachCurrentTestView(): void {
    const run = activeTestRun
    if (!run) {
      testRunning.value = false
      return
    }
    run.detached = true
    persistAccountTestRunSession(run, true)
    activeTestRun = undefined
    testRunning.value = false
    stopAccountTestSessionHeartbeat(run)
    run.controller.abort()
  }

  function finishAccountTestRun(run: AccountTestRunContext): void {
    if (activeTestRun !== run) return
    activeTestRun = undefined
    testRunning.value = false
  }

  function isRunAttached(run: AccountTestRunContext): boolean {
    return (
      activeTestRun === run
      && !run.detached
      && run.viewToken === testViewToken
      && testingAccount.value?.id === run.account.id
    )
  }

  function restoreStoppingAccountTestRun(account: AccountListItem): boolean {
    const run = activeTestRun
    if (!run || !run.stopRequested || run.account.id !== account.id) return false
    testModalOpen.value = true
    message.info('正在停止测试，等待后台任务确认停止')
    return true
  }

  function isAccountTestTaskTerminal(task: AccountTestTask | undefined): boolean {
    return task?.status === 'success' || task?.status === 'failed' || task?.status === 'canceled'
  }

  function nextTestViewToken(): number {
    testViewToken += 1
    return testViewToken
  }

  function isCurrentTestView(viewToken: number, accountId: string): boolean {
    return viewToken === testViewToken && testingAccount.value?.id === accountId
  }

  function createAccountTestSession(scopeParams?: { systemAccountId: string }) {
    return createAccountTestSessionRequest({
      isManagementView: options.isManagementView.value,
      scopeParams
    })
  }

  function startAccountTestSessionHeartbeat(run: AccountTestRunContext): void {
    const sessionId = run.sessionId
    if (!sessionId || run.detached || run.stopRequested) return
    stopAccountTestSessionHeartbeat(run)
    run.heartbeatTimer = window.setInterval(() => {
      void heartbeatAccountTestSessionRequest({
        isManagementView: options.isManagementView.value,
        scopeParams: run.scopeParams,
        sessionId
      }).catch((error) => {
        console.error(error)
      })
    }, accountTestSessionHeartbeatIntervalMs)
  }

  function stopAccountTestSessionHeartbeat(run: AccountTestRunContext): void {
    if (run.heartbeatTimer === undefined) return
    window.clearInterval(run.heartbeatTimer)
    run.heartbeatTimer = undefined
  }

  async function completeAccountTestRunSession(run: AccountTestRunContext): Promise<void> {
    if (!run.sessionId) return
    try {
      await completeAccountTestSessionRequest({
        isManagementView: options.isManagementView.value,
        scopeParams: run.scopeParams,
        sessionId: run.sessionId
      })
    } catch (error) {
      console.error(error)
    }
  }

  async function cancelAccountTestRunBackend(run: AccountTestRunContext): Promise<void> {
    const cancellations: Promise<unknown>[] = []
    if (run.task && run.stoppedTaskId !== run.task.id) {
      run.stoppedTaskId = run.task.id
      cancellations.push(cancelAccountTestTaskRequest({
        isManagementView: options.isManagementView.value,
        scopeParams: run.scopeParams,
        taskId: run.task.id
      }))
    }
    if (run.sessionId && run.stoppedSessionId !== run.sessionId) {
      run.stoppedSessionId = run.sessionId
      cancellations.push(cancelAccountTestSessionRequest({
        isManagementView: options.isManagementView.value,
        scopeParams: run.scopeParams,
        sessionId: run.sessionId
      }))
    }
    await Promise.all(cancellations.map(async (cancellation) => {
      try {
        await cancellation
      } catch (error) {
        console.error(error)
      }
    }))
  }

  function submitAccountTest(run: AccountTestRunContext, payload: AccountTestPayload): Promise<AccountTestTask> {
    if (!run.sessionId) {
      return Promise.reject(new Error('测试会话尚未创建'))
    }
    return submitAccountTestTask({
      account: run.account,
      accountScopeParams: run.scopeParams,
      draftMode: run.draftMode,
      draftPayload: run.draftPayload,
      isManagementView: options.isManagementView.value,
      payload,
      sessionId: run.sessionId
    })
  }

  function fetchAccountTestTask(run: AccountTestRunContext, taskId: string): Promise<AccountTestTask> {
    return fetchAccountTestTaskRequest({
      isManagementView: options.isManagementView.value,
      scopeParams: run.scopeParams,
      signal: run.controller.signal,
      taskId
    })
  }

  function waitForSubmittedAccountTestResult(
    run: AccountTestRunContext,
    initialTask: AccountTestTask,
    payload: AccountTestPayload,
    submittedAtMs: number
  ): Promise<AccountTestResult> {
    return waitForAccountTestResult({
      account: run.account,
      cancelTask: async (taskId) => {
        await cancelAccountTestTaskRequest({
          isManagementView: options.isManagementView.value,
          scopeParams: run.scopeParams,
          taskId
        })
      },
      currentTestEndpointMode: () => payload.testEndpointMode ?? 'account_default',
      currentModel: () => payload.model ?? '',
      fetchTask: (_taskId, _account, signal) => fetchAccountTestTaskRequest({
        isManagementView: options.isManagementView.value,
        scopeParams: run.scopeParams,
        signal,
        taskId: _taskId
      }),
      initialTask,
      onTaskSettled: () => undefined,
      onUpdate: (task) => {
        run.task = task
        if (task.status === 'running' && run.observedRunningAtMs === undefined) {
          run.observedRunningAtMs = Date.now()
          activeRunObservedRunningAtMs.value = run.observedRunningAtMs
        }
        persistAccountTestRunSession(run, true)
        if (isRunAttached(run)) {
          activeSingleTestTask.value = task
        }
      },
      signal: run.controller.signal,
      submittedAtMs
    })
  }

  function persistAccountTestRunSession(run: AccountTestRunContext, running: boolean): void {
    if (!run.restorable || !run.sessionId || !run.task) return
    writeAccountTestRunSession({
      sessionId: run.sessionId,
      isManagementView: options.isManagementView.value,
      scopeParams: run.scopeParams,
      model: run.model,
      modelOptions: run.modelOptions,
      testEndpointMode: run.task.testEndpointMode ?? run.endpointMode,
      testEndpointModes: run.endpointModes,
      testingAccount: run.account,
      activeTask: run.task,
      result: run.result ?? run.task.result,
      running
    })
  }

  function clearRunSessionSnapshot(run: AccountTestRunContext): void {
    if (!run.restorable) return
    clearStoredAccountTestRunSession(options.isManagementView.value, run.account.id)
  }

  function accountTestTaskScopeParams(
    account: AccountListItem,
    activeDraftMode: AccountTestDraftMode | undefined,
    draftPayload: AccountDraftTestPayload['account'] | undefined
  ): { systemAccountId: string } | undefined {
    return activeDraftMode === 'create' && draftPayload
      ? options.accountScopeParams.value
      : accountOperationScopeParams(account, options.accountScopeParams.value)
  }

  return {
    activeSingleTestTask,
    activeRunObservedRunningAtMs,
    chatTargets,
    closeTestModal,
    draftTestingAccountPayload,
    loadAccountTestModelOptions,
    openDraftTestModal,
    openSavedDraftTestModal,
    openTestModal,
    runAccountTest,
    stopAccountTest,
    testEndpointModes,
    testForm,
    testKind,
    testModalOpen,
    testModelOptions,
    testModelOptionsTruncated,
    testModelsError,
    testModelsLoading,
    testModelsReady,
    testResult,
    testRunning,
    testingAccount,
    updateAccountTestModel
  }
}
