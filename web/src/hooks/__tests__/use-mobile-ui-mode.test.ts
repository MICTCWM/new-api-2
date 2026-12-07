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
import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, test } from 'vitest'

import { useMobileUiMode } from '../use-mobile-ui-mode'

const STORAGE_KEY = 'mobile_ui_modes'

afterEach(() => {
  localStorage.removeItem(STORAGE_KEY)
})

describe('useMobileUiMode', () => {
  test('defaults to comfort and persists the original mode per page', () => {
    const { result } = renderHook(() => useMobileUiMode('usage-logs:common'))

    expect(result.current[0]).toBe('comfort')

    act(() => result.current[1]('classic'))

    expect(result.current[0]).toBe('classic')
    expect(JSON.parse(localStorage.getItem(STORAGE_KEY) ?? '{}')).toEqual({
      'usage-logs:common': 'classic',
    })
  })

  test('restores the saved mode after remounting', () => {
    localStorage.setItem(
      STORAGE_KEY,
      JSON.stringify({ proxy: 'classic', 'usage-logs:session': 'comfort' })
    )

    const proxy = renderHook(() => useMobileUiMode('proxy'))
    const session = renderHook(() => useMobileUiMode('usage-logs:session'))

    expect(proxy.result.current[0]).toBe('classic')
    expect(session.result.current[0]).toBe('comfort')
  })

  test('re-reads the saved mode when the page key changes', () => {
    localStorage.setItem(
      STORAGE_KEY,
      JSON.stringify({
        'usage-logs:common': 'classic',
        'usage-logs:session': 'comfort',
      })
    )

    const { result, rerender } = renderHook(
      ({ pageKey }: { pageKey: string }) => useMobileUiMode(pageKey),
      { initialProps: { pageKey: 'usage-logs:common' } }
    )

    expect(result.current[0]).toBe('classic')

    rerender({ pageKey: 'usage-logs:session' })

    expect(result.current[0]).toBe('comfort')
  })

  test('ignores malformed storage instead of crashing the page', () => {
    localStorage.setItem(STORAGE_KEY, '{not-json')

    const { result } = renderHook(() => useMobileUiMode('proxy'))

    expect(result.current[0]).toBe('comfort')
  })
})
