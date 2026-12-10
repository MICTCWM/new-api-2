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
import { render, screen } from '@testing-library/react'
import type { ComponentProps } from 'react'
import { describe, expect, test } from 'vitest'

import { TimingMetricsCell } from '../timing-metrics-cell'

type CellProps = ComponentProps<typeof TimingMetricsCell>

function renderCell(props: Partial<CellProps> = {}) {
  return render(
    <TimingMetricsCell
      useTimeSec={2.4}
      completionTokens={340}
      frtMs={1200}
      isStream
      {...props}
    />
  )
}

/**
 * 契约：时序单元格只暴露一个「首字」标识。
 *
 * 网关的快速首字（fast first token）只写进日志的 other.fast_first_token 供
 * 统计使用，不在界面上额外增加标识——即不改称首字文案，也不加任何 pill。
 */
describe('TimingMetricsCell first token row', () => {
  test('renders a single First token label in bar mode', () => {
    const { container } = renderCell()

    expect(screen.getByText('First token')).toBeInTheDocument()
    expect(screen.getByText('1.2s')).toBeInTheDocument()
    expect(screen.getByText('Duration')).toBeInTheDocument()
    expect(screen.getByText('2.4s')).toBeInTheDocument()

    // 没有改称、没有额外 pill
    expect(screen.queryByText('Real First Token')).toBeNull()
    expect(screen.queryByText('Fast First Token')).toBeNull()
    expect(container.textContent).not.toContain('Real First Token')
    expect(container.textContent).not.toContain('Fast First Token')
  })

  test('renders a single First token label in dot mode', () => {
    const { container } = renderCell({ indicator: 'dot' })

    expect(screen.getByText('First token')).toBeInTheDocument()
    expect(screen.getByText('2.4s')).toBeInTheDocument()

    // dot 模式只多两个状态圆点，没有第二个首字标识
    expect(container.querySelectorAll('span[aria-hidden="true"]')).toHaveLength(2)
    expect(container.textContent).not.toContain('Fast First Token')
  })

  test('hides the first-token row for non-stream requests', () => {
    renderCell({ isStream: false })

    expect(screen.queryByText('First token')).toBeNull()
    expect(screen.getByText('Duration')).toBeInTheDocument()
    expect(screen.getByText('2.4s')).toBeInTheDocument()
  })

  test('falls back to N/A when the first-token latency is missing', () => {
    renderCell({ frtMs: undefined })

    expect(screen.getByText('First token')).toBeInTheDocument()
    expect(screen.getByText('N/A')).toBeInTheDocument()
  })

  test('keeps the First token row when the latency is not positive', () => {
    renderCell({ frtMs: 0 })

    expect(screen.getByText('First token')).toBeInTheDocument()
    expect(screen.getByText('N/A')).toBeInTheDocument()
  })
})
