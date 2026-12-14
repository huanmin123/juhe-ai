import { describe, expect, it } from 'vitest'

import { buildChartTheme } from './chart'
import { darkTheme } from './themes/dark'
import { lightTheme } from './themes/light'

describe('buildChartTheme', () => {
  it('passes the definition chart through without deriving a second palette', () => {
    expect(buildChartTheme(lightTheme)).toBe(lightTheme.chart)
    expect(buildChartTheme(darkTheme)).toBe(darkTheme.chart)
    expect(buildChartTheme(darkTheme).palette).toHaveLength(12)
    expect(buildChartTheme(darkTheme).neutral.labelStrong).toBe('#d6dbd8')
  })
})
