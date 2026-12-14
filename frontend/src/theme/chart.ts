import type { AppChartTheme, ThemeDefinition } from './types'

// 图表色板直接定义在主题文件里；这一层只做校验/透传，不在运行时二次派生。
export function buildChartTheme(definition: ThemeDefinition): AppChartTheme {
  return definition.chart
}
