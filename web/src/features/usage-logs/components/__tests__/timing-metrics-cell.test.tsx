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

describe('TimingMetricsCell fast first token', () => {
  test('keeps the regular First token label when the feature is off', () => {
    const { rerender } = renderCell()

    expect(screen.getByText('First token')).toBeInTheDocument()
    expect(screen.queryByText('Real First Token')).toBeNull()
    expect(screen.queryByText('Fast First Token')).toBeNull()

    rerender(
      <TimingMetricsCell
        useTimeSec={2.4}
        completionTokens={340}
        frtMs={1200}
        isStream
        fastFirstToken={false}
      />
    )

    expect(screen.getByText('First token')).toBeInTheDocument()
    expect(screen.queryByText('Real First Token')).toBeNull()
    expect(screen.queryByText('Fast First Token')).toBeNull()
  })

  test('relabels the first-token row and shows the fast badge in bar mode', () => {
    renderCell({ fastFirstToken: true })

    expect(screen.getByText('Real First Token')).toBeInTheDocument()
    expect(screen.queryByText('First token')).toBeNull()

    const badge = screen.getByText('Fast First Token')
    expect(badge).toBeInTheDocument()
    expect(badge).toHaveClass(
      'rounded',
      'bg-muted',
      'px-1',
      'py-0.5',
      'text-[10px]',
      'text-muted-foreground'
    )

    // The displayed latency stays the real first-token time (frtMs),
    // not the placeholder timing.
    expect(screen.getByText('1.2s')).toBeInTheDocument()
  })

  test('shows the same relabel and badge in dot mode', () => {
    renderCell({ fastFirstToken: true, indicator: 'dot' })

    expect(screen.getByText('Real First Token')).toBeInTheDocument()
    expect(screen.getByText('Fast First Token')).toBeInTheDocument()
    expect(screen.queryByText('First token')).toBeNull()
  })

  test('keeps the badge visible with the neutral status variant when frt is missing', () => {
    renderCell({ fastFirstToken: true, frtMs: undefined })

    expect(screen.getByText('Real First Token')).toBeInTheDocument()
    expect(screen.getByText('Fast First Token')).toBeInTheDocument()
    expect(screen.getByText('N/A')).toBeInTheDocument()
  })

  test('hides the first-token row and badge for non-stream requests even when the flag is true', () => {
    renderCell({ isStream: false, fastFirstToken: true })

    expect(screen.queryByText('First token')).toBeNull()
    expect(screen.queryByText('Real First Token')).toBeNull()
    expect(screen.queryByText('Fast First Token')).toBeNull()

    // The duration row still renders for non-stream requests.
    expect(screen.getByText('Duration')).toBeInTheDocument()
  })
})
