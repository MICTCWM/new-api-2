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
import { describe, expect, test } from 'vitest'

import { LOG_TYPE_ENUM } from '../../constants'
import type { UsageLog } from '../../data/schema'
import { DetailsDialog } from '../dialogs/details-dialog'

function renderSessionDialog(other: Record<string, unknown>, isAdmin: boolean) {
  const log = {
    type: LOG_TYPE_ENUM.SESSION,
    channel: 62,
    other: JSON.stringify(other),
  } as UsageLog
  return render(
    <DetailsDialog
      log={log}
      isAdmin={isAdmin}
      open
      onOpenChange={() => undefined}
    />
  )
}

describe('details dialog session lifecycle', () => {
  test('hides paired From/To Channel rows for an admin account migration', () => {
    renderSessionDialog(
      {
        op: {
          params: {
            from_channel_id: 62,
            to_channel_id: 62,
            from_account_id: 17,
            to_account_id: 23,
          },
        },
      },
      true
    )

    expect(screen.queryByText('From Channel')).toBeNull()
    expect(screen.queryByText('To Channel')).toBeNull()
    expect(screen.getByText('From Account')).toBeInTheDocument()
    expect(screen.getByText('To Account')).toBeInTheDocument()
    // The single Channel row above the account rows is preserved.
    expect(screen.getAllByText('Channel').length).toBeGreaterThan(0)
  })

  test('keeps From/To Channel rows for a real channel migration', () => {
    renderSessionDialog(
      {
        op: {
          params: { from_channel_id: 3, to_channel_id: 8 },
        },
      },
      true
    )

    expect(screen.getByText('From Channel')).toBeInTheDocument()
    expect(screen.getByText('To Channel')).toBeInTheDocument()
    expect(screen.queryByText('From Account')).toBeNull()
    expect(screen.queryByText('To Account')).toBeNull()
  })

  test('hides From/To Account rows for non-admin viewers', () => {
    renderSessionDialog(
      {
        op: {
          params: {
            from_channel_id: 62,
            to_channel_id: 62,
            from_account_id: 17,
            to_account_id: 23,
          },
        },
      },
      false
    )

    expect(screen.queryByText('From Account')).toBeNull()
    expect(screen.queryByText('To Account')).toBeNull()
    expect(screen.queryByText('From Channel')).toBeNull()
    expect(screen.queryByText('To Channel')).toBeNull()
  })
})
