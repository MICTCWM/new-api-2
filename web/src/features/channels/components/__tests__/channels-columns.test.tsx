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
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { CHANNEL_TYPE_COMMAND, CHANNEL_TYPE_COMMAND_GO } from '../../constants'
import type { Channel } from '../../types'
import { BalanceCell, CodeProviderUsageCell } from '../channels-columns'
import { ChannelsProvider } from '../channels-provider'

type ApiMethod = (url: string, config?: unknown) => Promise<{ data: unknown }>
type MockableApi = { get: ApiMethod; post: ApiMethod }

const apiClient = api as unknown as MockableApi
const originalGet = apiClient.get
const originalPost = apiClient.post

const commandGoChannel = {
  id: 63,
  type: CHANNEL_TYPE_COMMAND_GO,
  name: 'Command Go pool channel',
  status: 1,
  balance: 0,
  used_quota: 0,
} as unknown as Channel

const commandChannel = {
  id: 62,
  type: CHANNEL_TYPE_COMMAND,
  name: 'Command channel',
  status: 1,
  balance: 0,
  used_quota: 0,
} as unknown as Channel

function usageWindow(percent: number) {
  const limit = 10
  const used = (limit * percent) / 100
  return {
    used_micro_usd: used * 1_000_000,
    limit_micro_usd: limit * 1_000_000,
    remaining_micro_usd: (limit - used) * 1_000_000,
    used_usd: used,
    limit_usd: limit,
    remaining_usd: limit - used,
    percent,
    reset_at: 0,
  }
}

function commandUsageResponse(pooled: boolean) {
  return {
    success: true,
    data: {
      channel_id: 62,
      five_hour: usageWindow(42),
      week: usageWindow(20),
      month: usageWindow(10),
      pool: usageWindow(55),
      split_pools: false,
      pooled,
      flash_pool_active: true,
      pro_pool_active: true,
      pricing_period: 'off_peak',
      rpm_count: 0,
      rpm_limit: 0,
      rpm_reset_at: 0,
      concurrency_count: 0,
      concurrency_limit: 0,
    },
  }
}

function mockCommandUsage(pooled: boolean) {
  const getSpy = vi.fn(async (url: string) => {
    if (url === '/api/channel/62/command/usage') {
      return { data: commandUsageResponse(pooled) }
    }
    if (url === '/api/channel/code-provider/session-usage') {
      return { data: { success: true, data: [] } }
    }
    throw new Error(`Unexpected GET ${url}`)
  })
  apiClient.get = getSpy
  return getSpy
}

afterEach(() => {
  apiClient.get = originalGet
  apiClient.post = originalPost
})

function renderWithQueryClient(node: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(
    <QueryClientProvider client={queryClient}>{node}</QueryClientProvider>
  )
}

describe('Command Go channel cells', () => {
  test('does not fetch command usage for type 63 channels', async () => {
    const getSpy = vi.fn(async () => ({ data: { success: true } }))
    apiClient.get = getSpy

    renderWithQueryClient(<CodeProviderUsageCell channel={commandGoChannel} />)

    expect(
      await screen.findByLabelText('Manage accounts in Pool Management')
    ).toBeVisible()
    expect(getSpy).not.toHaveBeenCalled()
  })

  test('refreshes the account pool instead of the generic balance endpoint for type 63 channels', async () => {
    const getSpy = vi.fn(async (url: string) => {
      throw new Error(`Unexpected GET ${url}`)
    })
    const postSpy = vi.fn(async (url: string) => {
      if (url === '/api/channel/63/commandgo/accounts/refresh') {
        return { data: { success: true, data: { refreshed: 1, failed: [] } } }
      }
      throw new Error(`Unexpected POST ${url}`)
    })
    apiClient.get = getSpy
    apiClient.post = postSpy

    const { container } = renderWithQueryClient(
      <ChannelsProvider>
        <BalanceCell channel={commandGoChannel} />
      </ChannelsProvider>
    )

    const remainingBadge = container.querySelector('.cursor-pointer')
    expect(remainingBadge).not.toBeNull()
    fireEvent.click(remainingBadge as Element)

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        '/api/channel/63/commandgo/accounts/refresh',
        {},
        expect.anything()
      )
    })
    // The generic balance update path must not be used for type 63.
    expect(getSpy).not.toHaveBeenCalled()
  })
})

describe('Command channel usage cell', () => {
  test('renders the pool placeholder for a pooled type 62 channel', async () => {
    mockCommandUsage(true)

    renderWithQueryClient(<CodeProviderUsageCell channel={commandChannel} />)

    const placeholder = await screen.findByLabelText(
      'Manage accounts in Pool Management'
    )
    expect(placeholder).toBeVisible()
    expect(placeholder).toHaveTextContent('—')
    expect(screen.queryByText('5 hours')).toBeNull()
  })

  test('keeps rendering usage windows for a type 62 channel without a pool', async () => {
    mockCommandUsage(false)

    renderWithQueryClient(<CodeProviderUsageCell channel={commandChannel} />)

    expect(await screen.findByText('5 hours')).toBeVisible()
    expect(screen.getByText('42%')).toBeVisible()
    expect(screen.getByRole('img', { name: 'Total pool: 55%' })).toBeVisible()
    expect(
      screen.queryByLabelText('Manage accounts in Pool Management')
    ).toBeNull()
  })
})
