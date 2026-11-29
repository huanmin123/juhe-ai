import {
  ApartmentOutlined,
  ApiOutlined,
  AppstoreOutlined,
  AudioOutlined,
  BarChartOutlined,
  BellOutlined,
  BranchesOutlined,
  CarryOutOutlined,
  ClusterOutlined,
  CustomerServiceOutlined,
  ExperimentOutlined,
  FileSearchOutlined,
  FilterOutlined,
  FundOutlined,
  GlobalOutlined,
  HistoryOutlined,
  LinkOutlined,
  MessageOutlined,
  NodeIndexOutlined,
  PictureOutlined,
  ProfileOutlined,
  SafetyCertificateOutlined,
  SafetyOutlined,
  SettingOutlined,
  SortAscendingOutlined,
  TeamOutlined,
  ThunderboltOutlined,
  UserSwitchOutlined,
  VideoCameraOutlined
} from '@ant-design/icons-vue'
import type { Component } from 'vue'
import { h } from 'vue'

// 侧栏菜单与「功能管理」抽屉共用的图标映射。路由 path 决定行图标，
// menuGroup 决定二级组图标；新增菜单时必须在此登记，否则回退为无图标。

const ApiKeyMenuIcon = () =>
  h('span', { class: 'anticon menu-api-key-icon', role: 'img', 'aria-hidden': 'true' }, [
    h(
      'svg',
      {
        viewBox: '0 0 1024 1024',
        width: '1em',
        height: '1em',
        fill: 'none',
        focusable: 'false'
      },
      [
        h('circle', { cx: '336', cy: '512', r: '152', stroke: 'currentColor', 'stroke-width': '72' }),
        h('circle', { cx: '336', cy: '512', r: '42', fill: 'currentColor' }),
        h('path', {
          d: 'M488 512h360M648 512v112M768 512v96',
          stroke: 'currentColor',
          'stroke-width': '72',
          'stroke-linecap': 'round',
          'stroke-linejoin': 'round'
        })
      ]
    )
  ])

export const menuIconMap: Record<string, Component> = {
  // 演练场六页（演练场设计 §2）：模型能力试玩台，对话/图片/视频/语音/向量/重排
  // 同组区分图标（向量 ClusterOutlined、重排 SortAscendingOutlined 与 AI 账户六域同款）。
  '/playground/chat': ExperimentOutlined,
  '/playground/images': PictureOutlined,
  '/playground/videos': VideoCameraOutlined,
  '/playground/speech': AudioOutlined,
  '/playground/embeddings': ClusterOutlined,
  '/playground/rerank': SortAscendingOutlined,
  '/my-models': AppstoreOutlined,
  // 模型广场（模型广场页与供应商目录退役设计 §4）：双路由同组件，沿用同款网格图标。
  '/models': AppstoreOutlined,
  // AI 账户六域菜单（M2 + 向量/重排拆分）：对话/向量/重排/视频/音频/图像图标
  // 区分，双面共用同一组图标（向量 ClusterOutlined、重排 SortAscendingOutlined）。
  '/my-accounts/chat': MessageOutlined,
  '/my-accounts/embedding': ClusterOutlined,
  '/my-accounts/rerank': SortAscendingOutlined,
  '/my-accounts/video': VideoCameraOutlined,
  '/my-accounts/audio': CustomerServiceOutlined,
  '/my-accounts/image': PictureOutlined,
  // 任务中心在用户面和管理面共用任务图标。
  '/my-media-jobs': CarryOutOutlined,
  '/media-jobs': CarryOutOutlined,
  '/accounts/chat': MessageOutlined,
  '/accounts/embedding': ClusterOutlined,
  '/accounts/rerank': SortAscendingOutlined,
  '/accounts/video': VideoCameraOutlined,
  '/accounts/audio': CustomerServiceOutlined,
  '/accounts/image': PictureOutlined,
  '/my-groups': ApartmentOutlined,
  '/groups': ApartmentOutlined,
  '/system-teams': TeamOutlined,
  '/authorization-teams': TeamOutlined,
  '/my-teams': TeamOutlined,
  '/my-authorizations': SafetyCertificateOutlined,
  '/my-authorization-team-usage': FundOutlined,
  '/my-authorization-user-usage': HistoryOutlined,
  '/authorizations': SafetyCertificateOutlined,
  '/authorization-team-usage': FundOutlined,
  '/authorization-user-usage': HistoryOutlined,
  '/my-api-keys': ApiKeyMenuIcon,
  '/api-keys': ApiKeyMenuIcon,
  '/my-route-strategies': BranchesOutlined,
  '/route-strategies': BranchesOutlined,
  '/my-scheduling-preferences': ThunderboltOutlined,
  '/scheduling-preferences': ThunderboltOutlined,
  '/my-model-checks': ExperimentOutlined,
  '/model-checks': ExperimentOutlined,
  '/proxies': NodeIndexOutlined,
  '/my-stats': BarChartOutlined,
  '/stats': BarChartOutlined,
  '/my-ai-performance': BarChartOutlined,
  '/ai-performance': BarChartOutlined,
  '/my-ai-health': SafetyCertificateOutlined,
  '/ai-health': SafetyCertificateOutlined,
  '/my-usage-stats': FundOutlined,
  '/usage-stats': FundOutlined,
  '/my-usage-records': HistoryOutlined,
  '/usage-records': HistoryOutlined,
  '/my-operation-logs': ProfileOutlined,
  '/operation-logs': ProfileOutlined,
  '/public-api-logs': ApiOutlined,
  '/audit-logs': FileSearchOutlined,
  '/ip-stats': GlobalOutlined,
  // 我的安全策略 / 安全策略（API Key 安全策略与出站内容脱敏设计）：出站内容
  // 脱敏用盾形（SafetyOutlined）与授权域 SafetyCertificateOutlined、响应检查
  // 策略 FilterOutlined 区分，双面同款。
  '/my-security-policies': SafetyOutlined,
  '/security-policies': SafetyOutlined,
  '/response-inspection-policies': FilterOutlined,
  '/external-integration-sources': LinkOutlined,
  '/announcements': BellOutlined,
  '/settings': SettingOutlined,
  '/system-accounts': TeamOutlined
}

export const menuGroupIconMap: Record<string, Component> = {
  // 2026-10-17 菜单重组：供应商/代理作为全局配置归入系统运维，AI 账户组与用户侧同名同图标。
  'ai-assets': UserSwitchOutlined,
  'ai-dispatch': ApiOutlined,
  authorization: SafetyCertificateOutlined,
  'log-management': ProfileOutlined,
  // 用户面「AI 账户」分组沿用原 /my-accounts 的 UserSwitchOutlined。
  'my-accounts': UserSwitchOutlined,
  // 演练场分组（docs/functions/演练场设计.md §2）。
  playground: ExperimentOutlined,
  // 媒体工作室分组图标（规划 F1 三处接线）。
  'my-authorization': SafetyCertificateOutlined,
  'system-operations': SettingOutlined
}

export function menuIconFor(path: string): Component | undefined {
  return menuIconMap[path]
}

export function menuGroupIconFor(menuGroup: string): Component | undefined {
  return menuGroupIconMap[menuGroup]
}
