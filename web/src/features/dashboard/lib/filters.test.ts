/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import {
  DASHBOARD_CHART_PREFERENCES_STORAGE_KEY,
  DEFAULT_DASHBOARD_CHART_PREFERENCES,
} from '../constants'
import {
  buildDefaultDashboardFilters,
  buildTimeRangePresetFilters,
  getDashboardTimeRange,
  getDashboardTimeRangeGranularity,
  getSavedChartPreferences,
} from './filters'

const NOW = new Date(2026, 11, 19, 15, 30, 45, 123)

beforeEach(() => {
  localStorage.clear()
})

afterEach(() => {
  vi.useRealTimers()
})

describe('getDashboardTimeRange', () => {
  test('today starts at local midnight and ends at now', () => {
    const { start, end } = getDashboardTimeRange('today', NOW)
    expect(start.getFullYear()).toBe(2026)
    expect(start.getMonth()).toBe(11)
    expect(start.getDate()).toBe(19)
    expect(start.getHours()).toBe(0)
    expect(start.getMinutes()).toBe(0)
    expect(start.getSeconds()).toBe(0)
    expect(start.getMilliseconds()).toBe(0)
    expect(end.getTime()).toBe(NOW.getTime())
  })

  test('yesterday covers the whole local day', () => {
    const { start, end } = getDashboardTimeRange('yesterday', NOW)
    expect(start.getFullYear()).toBe(2026)
    expect(start.getMonth()).toBe(11)
    expect(start.getDate()).toBe(18)
    expect(start.getHours()).toBe(0)
    expect(start.getMinutes()).toBe(0)
    expect(start.getSeconds()).toBe(0)
    expect(end.getDate()).toBe(18)
    expect(end.getHours()).toBe(23)
    expect(end.getMinutes()).toBe(59)
    expect(end.getSeconds()).toBe(59)
    expect(end.getMilliseconds()).toBe(999)
  })

  test('rolling presets end at now and span exact day counts', () => {
    const cases = [
      ['last24h', 1],
      ['last7d', 7],
      ['last14d', 14],
      ['last30d', 30],
    ] as const
    for (const [preset, days] of cases) {
      const { start, end } = getDashboardTimeRange(preset, NOW)
      expect(end.getTime()).toBe(NOW.getTime())
      expect(end.getTime() - start.getTime()).toBe(days * 86_400_000)
    }
  })

  test('30 day rolling window fits the self-service one-month limit', () => {
    const { start, end } = getDashboardTimeRange('last30d', NOW)
    const spanSeconds =
      Math.floor(end.getTime() / 1000) - Math.floor(start.getTime() / 1000)
    expect(spanSeconds).toBe(2_592_000)
    expect(spanSeconds).toBeLessThanOrEqual(2_592_000)
  })
})

describe('range presets', () => {
  test('maps presets to chart granularities', () => {
    expect(getDashboardTimeRangeGranularity('today')).toBe('hour')
    expect(getDashboardTimeRangeGranularity('yesterday')).toBe('hour')
    expect(getDashboardTimeRangeGranularity('last24h')).toBe('hour')
    expect(getDashboardTimeRangeGranularity('last7d')).toBe('day')
    expect(getDashboardTimeRangeGranularity('last14d')).toBe('day')
    expect(getDashboardTimeRangeGranularity('last30d')).toBe('week')
  })

  test('builds filters with preset, timestamps and granularity', () => {
    const filters = buildTimeRangePresetFilters('last7d', { now: NOW })
    expect(filters.timeRangePreset).toBe('last7d')
    expect(filters.time_granularity).toBe('day')
    expect(filters.end_timestamp.getTime()).toBe(NOW.getTime())
    expect(NOW.getTime() - filters.start_timestamp.getTime()).toBe(
      7 * 86_400_000
    )
  })
})

describe('default dashboard filters', () => {
  test('defaults to today', () => {
    vi.useFakeTimers()
    vi.setSystemTime(NOW)

    const filters = buildDefaultDashboardFilters({
      ...DEFAULT_DASHBOARD_CHART_PREFERENCES,
    })
    expect(filters.timeRangePreset).toBe('today')
    expect(filters.time_granularity).toBe('hour')
    expect(filters.start_timestamp?.getHours()).toBe(0)
    expect(filters.start_timestamp?.getMinutes()).toBe(0)
    expect(filters.end_timestamp?.getTime()).toBe(NOW.getTime())
  })

  test('respects the saved default granularity for the initial range', () => {
    vi.useFakeTimers()
    vi.setSystemTime(NOW)

    const filters = buildDefaultDashboardFilters({
      ...DEFAULT_DASHBOARD_CHART_PREFERENCES,
      defaultTimeGranularity: 'day',
    })
    expect(filters.timeRangePreset).toBe('today')
    expect(filters.time_granularity).toBe('day')
  })

  test('ignores the legacy defaultTimeRangeDays preference', () => {
    localStorage.setItem(
      DASHBOARD_CHART_PREFERENCES_STORAGE_KEY,
      JSON.stringify({
        defaultTimeRangeDays: 29,
        defaultTimeGranularity: 'day',
      })
    )
    const preferences = getSavedChartPreferences()
    expect(preferences.defaultTimeGranularity).toBe('day')
    expect(preferences).not.toHaveProperty('defaultTimeRangeDays')
  })
})
