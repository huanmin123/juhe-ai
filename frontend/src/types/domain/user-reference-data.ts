import type { RouteStrategyMode, RouteStrategyStatus } from './access'

export interface UserDefaultGroupReference {
  id: string
  name: string
}

export interface UserDefaultRouteStrategyReference {
  id: string
  name: string
  mode: RouteStrategyMode
  status: RouteStrategyStatus
}

/**
 * ui-bootstrap 引用数据（T260 收敛后形状）：分组归属是 owner 级单一资源，
 * 响应为 vendor 无关的 `defaultGroup`，无 per-provider 维度。
 */
export interface UserReferenceData {
  systemAccountId: string
  /** owner 的唯一默认分组；owner 无默认分组时缺省。 */
  defaultGroup?: UserDefaultGroupReference
  /** 默认组绑定的默认路由策略引用（Go uibootstrap 随默认组下发），前端当前不读，属契约镜像。 */
  defaultRouteStrategy?: UserDefaultRouteStrategyReference
  /** 后端按启用默认分组及其启用默认路由的稳定顺序选出的首选默认路由。 */
  preferredDefaultRouteStrategy?: UserDefaultRouteStrategyReference
}
