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
import { render, renderHook, screen } from '@testing-library/react'
import type { ReactElement } from 'react'
import { describe, expect, test } from 'vitest'

import type { UsageLog } from '../../data/schema'
import { useSessionLogsColumns } from '../columns/session-logs-columns'

function renderChannelCell(other: Record<string, unknown>, channel = 62) {
  const { result } = renderHook(() => useSessionLogsColumns())
  const column = result.current.find((col) => col.id === 'channel')
  if (!column?.cell) {
    throw new Error('channel column cell is missing')
  }
  const log = { other: JSON.stringify(other), channel } as UsageLog
  const cell = column.cell as unknown as (context: {
    row: { original: UsageLog }
  }) => ReactElement
  return render(cell({ row: { original: log } }))
}

describe('session logs channel column', () => {
  test('hides the misleading 62 → 62 channel arrow for a same-channel account migration', () => {
    const { container } = renderChannelCell({
      op: {
        params: {
          from_channel_id: 62,
          to_channel_id: 62,
          from_account_id: 17,
          to_account_id: 23,
        },
      },
    })

    expect(screen.queryByText('62 → 62')).toBeNull()
    expect(container.textContent).not.toContain('62 → 62')
    expect(screen.getByText('Account 17 → 23')).toBeInTheDocument()
  })

  test('hides the channel arrow when equal channel ids are strings (account migration)', () => {
    renderChannelCell({
      op: {
        params: {
          from_channel_id: '62',
          to_channel_id: '62',
          from_account_id: 17,
          to_account_id: 23,
        },
      },
    })

    expect(screen.queryByText('62 → 62')).toBeNull()
    expect(screen.getByText('Account 17 → 23')).toBeInTheDocument()
  })

  test('still renders the channel arrow for a real channel migration', () => {
    renderChannelCell({
      op: {
        params: { from_channel_id: 3, to_channel_id: 8 },
      },
    })

    expect(screen.getByText('3 → 8')).toBeInTheDocument()
  })

  test('keeps the channel arrow alongside the account row when channels differ', () => {
    renderChannelCell({
      op: {
        params: {
          from_channel_id: 3,
          to_channel_id: 8,
          from_account_id: 17,
          to_account_id: 23,
        },
      },
    })

    expect(screen.getByText('3 → 8')).toBeInTheDocument()
    expect(screen.getByText('Account 17 → 23')).toBeInTheDocument()
  })
})
