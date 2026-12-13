<template>
  <div class="family-probe-stack">
    <section class="probe-toggle-row">
      <div class="probe-toggle-label">
        <span>后台自动探测</span>
        <a-tooltip title="关闭后系统不再自动检查/恢复整族子账户；手动测试和真实请求不受影响。特供、锁死等依赖自动恢复的功能将不可用。">
          <QuestionCircleOutlined class="probe-toggle-help" />
        </a-tooltip>
      </div>
      <a-switch
        v-model:checked="backgroundProbeEnabled"
        checked-children="开启"
        un-checked-children="关闭"
        @update:checked="handleBackgroundProbeToggle"
      />
    </section>

    <section v-if="showContinuousProbe" class="probe-toggle-row">
      <div class="probe-toggle-label">
        <span>持续恢复探活</span>
        <a-tooltip :title="continuousProbeTooltipText">
          <QuestionCircleOutlined class="probe-toggle-help" />
        </a-tooltip>
      </div>
      <a-switch
        v-model:checked="continuousProbeEnabled"
        :disabled="manualProbeMode"
        checked-children="开启"
        un-checked-children="关闭"
      />
    </section>
  </div>
</template>

<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import { Modal } from 'ant-design-vue'
import { computed } from 'vue'

import { message } from '@/lib/antd'

/**
 * 父编辑的「探测开关」卡内容（设计 §13.4）：后台自动探测总开关 + 持续恢复探活，
 * 作用于整族。账户编辑里这两行内联在「稳定性与锁死」卡中，且和锁死运行态、
 * 特供摘要绑在一起；那些是子账户专属事实，父层级不展示，所以这里单独成组。
 * 该弹窗的源码文案被回归脚本按源码断言（account-background-probe-toggle-regression），
 * 不从中抽取共用。
 */
withDefaults(defineProps<{
  /** 媒体域不展示持续恢复探活（与普通账户编辑同口径；值仍随 shared 原样保存）。 */
  showContinuousProbe?: boolean
}>(), {
  showContinuousProbe: true
})
const backgroundProbeEnabled = defineModel<boolean>('backgroundProbeEnabled', { required: true })
const continuousProbeEnabled = defineModel<boolean>('continuousProbeEnabled', { required: true })

const manualProbeMode = computed(() => !backgroundProbeEnabled.value)

const continuousProbeTooltipText = computed(() => manualProbeMode.value
  ? '仅在后台自动探测开启时生效'
  : '仅影响子账户进入临时不可调用后的后台恢复探测。关闭后仍在前 10 分钟按退避有限复测；最终复测仍失败才标记异常。周期健康检查、首次激活、人工测试和限流恢复不受影响。')

// 关闭需确认整族后果，取消则回弹；重新开启提示即时健康检查（与账户编辑同一交互）。
function handleBackgroundProbeToggle(checked: boolean | string | number): void {
  if (checked !== false) {
    message.info('重新开启后将为全部子账户安排一次即时健康检查')
    return
  }
  Modal.confirm({
    title: '确认关闭整族后台自动探测？',
    content: '将清除全部子账户的待检查/冷却/限流状态；质量隔离转为异常；自动取消子账户特供并释放名额；自动解除子账户锁死。手动测试和真实请求不受影响。',
    okText: '关闭探测',
    cancelText: '取消',
    onOk: () => {},
    onCancel: () => {
      backgroundProbeEnabled.value = true
    }
  })
}
</script>

<style scoped>
.family-probe-stack {
  display: grid;
  gap: 4px;
  min-width: 0;
}

.probe-toggle-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  min-height: 32px;
}

.probe-toggle-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  color: var(--juhe-fg-soft);
  font-weight: 500;
}

.probe-toggle-help {
  color: var(--juhe-muted);
  cursor: help;
}
</style>
