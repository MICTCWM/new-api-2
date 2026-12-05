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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { Row } from '@tanstack/react-table'
import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { CHANNEL_TYPE_COMMAND, CHANNEL_TYPE_COMMAND_GO } from '../../constants'
import type { Channel } from '../../types'
import { ChannelsProvider } from '../channels-provider'
import { DataTableRowActions } from '../data-table-row-actions'

const { navigateMock } = vi.hoisted(() => ({ navigateMock: vi.fn() }))

vi.mock('@tanstack/react-router', () => ({
  useNavigate: () => navigateMock,
}))

type ApiMethod = (url: string, config?: unknown) => Promise<{ data: unknown }>
type MockableApi = { get: ApiMethod; post: ApiMethod }

const apiClient = api as unknown as MockableApi
const originalGet = apiClient.get

const COMMAND_CHANNEL_ID = 9001

function buildChannel(id: number, type: number): Channel {
  return {
    id,
    type,
    name: `channel-${id}`,
    status: 1,
    balance: 0,
    used_quota: 0,
    channel_info: {
      is_multi_key: false,
      multi_key_size: 0,
      multi_key_polling_index: 0,
      multi_key_mode: 'random',
    },
  } as unknown as Channel
}

function commandUsageResponse(pooled: boolean) {
  return { success: true, data: { channel_id: COMMAND_CHANNEL_ID, pooled } }
}

function commandUsageUrl(channelId: number): string {
  return `/api/channel/${channelId}/command/usage`
}

function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
}

function renderRowActions(channel: Channel, queryClient = createQueryClient()) {
  return render(
    <QueryClientProvider client={queryClient}>
      <ChannelsProvider>
        <DataTableRowActions row={{ original: channel } as Row<Channel>} />
      </ChannelsProvider>
    </QueryClientProvider>
  )
}

function mockApi(pooled: boolean) {
  const getSpy = vi.fn(async (url: string) => {
    if (url === commandUsageUrl(COMMAND_CHANNEL_ID)) {
      return { data: commandUsageResponse(pooled) }
    }
    return { data: { success: true } }
  })
  apiClient.get = getSpy
  return getSpy
}

function openRowMenu() {
  fireEvent.click(screen.getByRole('button', { name: 'Open menu' }))
}

beforeEach(() => {
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'admin',
    role: ROLE.SUPER_ADMIN,
  })
})

afterEach(() => {
  navigateMock.mockClear()
  apiClient.get = originalGet
})

describe('DataTableRowActions pool management entry', () => {
  test.each([
    { id: 9001, type: CHANNEL_TYPE_COMMAND, label: 'Command' },
    { id: 9002, type: CHANNEL_TYPE_COMMAND_GO, label: 'Command Go' },
  ])(
    'opens the account pool page for a type $type ($label) channel',
    ({ id, type }) => {
      renderRowActions(buildChannel(id, type))

      fireEvent.click(screen.getByRole('button', { name: 'Pool Management' }))

      expect(navigateMock).toHaveBeenCalledWith({
        to: '/channels/pool/$channelId',
        params: { channelId: String(id) },
        search: { type },
      })
    }
  )

  test('hides the account pool entry for channels without a pool', () => {
    renderRowActions(buildChannel(9100, 1))

    expect(screen.queryByRole('button', { name: 'Pool Management' })).toBeNull()
  })
})

describe('DataTableRowActions usage override entry', () => {
  test('hides the entry when the shared usage query reports a pooled type 62 channel', () => {
    mockApi(true)
    const queryClient = createQueryClient()
    queryClient.setQueryData(
      ['code-provider-usage', COMMAND_CHANNEL_ID],
      commandUsageResponse(true)
    )

    renderRowActions(buildChannel(COMMAND_CHANNEL_ID, CHANNEL_TYPE_COMMAND), queryClient)
    openRowMenu()

    expect(screen.getByRole('menu')).toBeInTheDocument()
    expect(
      screen.queryByRole('menuitem', { name: 'Fill usage settings' })
    ).toBeNull()
  })

  test('keeps the entry for a type 62 channel that owns its usage', () => {
    mockApi(false)
    const queryClient = createQueryClient()
    queryClient.setQueryData(
      ['code-provider-usage', COMMAND_CHANNEL_ID],
      commandUsageResponse(false)
    )

    renderRowActions(buildChannel(COMMAND_CHANNEL_ID, CHANNEL_TYPE_COMMAND), queryClient)
    openRowMenu()

    expect(
      screen.getByRole('menuitem', { name: 'Fill usage settings' })
    ).toBeInTheDocument()
  })

  test('does not read the command usage endpoint for channels outside type 62', () => {
    const getSpy = mockApi(false)

    renderRowActions(buildChannel(9100, 1))
    openRowMenu()

    expect(
      getSpy.mock.calls.some(([url]) => String(url).includes('/command/usage'))
    ).toBe(false)
  })
})
