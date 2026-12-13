import type { InjectionKey, Ref } from 'vue'

/**
 * 子账户编辑（父基线只读）注入键。
 *
 * AccountEditModal 以 `familyMember` prop 进入子账户编辑形态时 provide 该标记；
 * 父基线共享字段（Base URL、分组、代理、支持模型/协议、检查协议/模型、标签、
 * 时间计划、两个探活开关、错误与响应规则、到期时间）所在的混排子组件 inject
 * 后对各自只读区域加 inert 与置灰，专属字段照常可编辑。未 provide 时（新建、
 * 克隆、普通编辑、父账户编辑）inject 侧以 `ref(false)` 兜底，行为与现状一致。
 */
export const ACCOUNT_BASELINE_READONLY_KEY: InjectionKey<Readonly<Ref<boolean>>> = Symbol('accountBaselineReadonly')
