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
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { CommandGoPoolPage } from '../command-go-pool-page'

vi.mock('@tanstack/react-router', () => ({
  useNavigate: () => vi.fn(),
  useRouter: () => ({
    history: { canGoBack: () => false, back: vi.fn() },
  }),
}))

type ApiMethod = (url: string, config?: unknown) => Promise<{ data: unknown }>
type MockableApi = { get: ApiMethod; post: ApiMethod }

const apiClient = api as unknown as MockableApi
const originalGet = apiClient.get
const originalPost = apiClient.post

beforeEach(() => {
  apiClient.get = originalGet
  apiClient.post = originalPost
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'admin',
    role: ROLE.SUPER_ADMIN,
  })
})

afterEach(() => {
  vi.restoreAllMocks()
})

function installApiFixtures(
  options: {
    withAccount?: boolean
    monthlyCapZero?: boolean
    channelId?: number
    channelType?: number
    channelName?: string
    failChannel?: boolean
  } = {}
) {
  const channelId = options.channelId ?? 63
  const channelType = options.channelType ?? 63
  const accounts = options.withAccount
    ? [
        {
          id: 1,
          name: 'user_test',
          key_mask: 'user_te••••',
          status: 'error',
          last_error: 'upstream rejected',
          consecutive_failures: 1,
          last_used_at: 0,
          last_refreshed_at: 0,
          plan_id: '',
          windows: {
            five_hour: { used: 0, cap: 100, percent: 0, reset_at: 0 },
            weekly: { used: 0, cap: 100, percent: 0, reset_at: 0 },
            monthly: options.monthlyCapZero
              ? {
                  used: 0,
                  cap: 0,
                  percent: 0,
                  reset_at: 0,
                  used_usd: 0,
                  cap_usd: 0,
                  remaining: 0,
                  total: 0,
                }
              : { used: 0, cap: 100, percent: 0, reset_at: 0 },
          },
        },
      ]
    : []
  apiClient.get = async (url: string) => {
    if (url === `/api/channel/${channelId}`) {
      if (options.failChannel) {
        throw new Error('channel request failed')
      }
      return {
        data: {
          success: true,
          data: {
            id: channelId,
            name: options.channelName ?? 'Command Go pool',
            type: channelType,
          },
        },
      }
    }
    if (url === `/api/channel/${channelId}/commandgo/accounts`) {
      return {
        data: {
          success: true,
          data: {
            accounts,
            summary: {
              total: accounts.length,
              active: 0,
              error: Math.max(accounts.length, 1),
              no_quota: 0,
            },
          },
        },
      }
    }
    throw new Error(`Unexpected GET ${url}`)
  }
}

function renderPoolPage(channelId = 63, channelType?: number) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(
    <QueryClientProvider client={queryClient}>
      <CommandGoPoolPage channelId={channelId} channelType={channelType} />
    </QueryClientProvider>
  )
}

describe('CommandGoPoolPage channel header', () => {
  test('shows the channel name and Command type for a type 62 pool', async () => {
    installApiFixtures({
      channelId: 62,
      channelType: 62,
      channelName: 'Command pool channel',
    })
    renderPoolPage(62, 62)

    expect(await screen.findByText('Command pool channel')).toBeVisible()
    expect(screen.getByText('Command')).toBeVisible()
    expect(screen.queryByText('Command Go')).toBeNull()
  })

  test('falls back to the route channel type while the channel request is pending', async () => {
    installApiFixtures({ channelId: 62, channelType: 62, failChannel: true })
    renderPoolPage(62, 62)

    expect(
      await screen.findByText('Command', {
        selector: '[data-slot="badge"]',
      })
    ).toBeVisible()
    expect(screen.queryByText('Command Go')).toBeNull()
  })

  test('keeps the Command Go header for a pool URL without a type hint', async () => {
    installApiFixtures({ channelId: 63, channelType: 63 })
    renderPoolPage(63)

    expect(
      await screen.findByText('Command Go', {
        selector: '[data-slot="badge"]',
      })
    ).toBeVisible()
  })
})

describe('CommandGoPoolPage account quota rings', () => {
  test('shows a dash instead of 0 / 0 for a monthly window without a convertible cap', async () => {
    installApiFixtures({ withAccount: true, monthlyCapZero: true })
    renderPoolPage()

    expect(
      await screen.findByRole('img', { name: 'Monthly Window: -' })
    ).toBeVisible()
    expect(screen.queryByText('0 / 0')).toBeNull()
    expect(
      screen.getByRole('img', { name: '5-Hour Window: 0 / 100 (0%)' })
    ).toBeVisible()
  })
})

describe('CommandGoPoolPage dialogs', () => {
  test('opens the import dialog when Import Accounts is clicked', async () => {
    installApiFixtures()
    renderPoolPage()

    const importButton = await screen.findByRole('button', {
      name: 'Import Accounts',
    })
    fireEvent.click(importButton)

    expect(await screen.findByText('Import Command Go Accounts')).toBeVisible()
  })

  test('opens the delete confirmation dialog for status deletion', async () => {
    installApiFixtures()
    renderPoolPage()

    const deleteButton = await screen.findByRole('button', {
      name: 'Delete All Error Accounts',
    })
    await waitFor(() => expect(deleteButton).toBeEnabled())
    fireEvent.click(deleteButton)

    expect(await screen.findByText('Delete all error accounts?')).toBeVisible()
  })

  test('disables account mutations without channel OPERATE permission', async () => {
    installApiFixtures({ withAccount: true })
    useAuthStore.getState().auth.setUser({
      id: 2,
      username: 'read-only-admin',
      role: ROLE.ADMIN,
      permissions: {
        admin_permissions: {
          channel: { read: true, operate: false },
        },
      },
    })
    renderPoolPage()

    expect(
      await screen.findByRole('button', { name: 'Import Accounts' })
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: 'Update All Balances' })
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: 'Delete All Error Accounts' })
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: 'Delete All No-Quota Accounts' })
    ).toBeDisabled()

    fireEvent.click(await screen.findByLabelText('Select user_test'))
    expect(
      screen.getByRole('button', { name: 'Recover Selected' })
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: 'Delete Selected' })
    ).toBeDisabled()
  })

  test('warns when a batch refresh partially fails', async () => {
    installApiFixtures({ withAccount: true })
    apiClient.post = vi.fn(async () => ({
      data: {
        success: true,
        data: {
          refreshed: 2,
          failed: [{ id: 9, name: 'user_bad', error: 'boom' }],
        },
      },
    }))
    const warningSpy = vi.spyOn(toast, 'warning')
    renderPoolPage()

    const refreshButton = await screen.findByRole('button', {
      name: 'Update All Balances',
    })
    await waitFor(() => expect(refreshButton).toBeEnabled())
    fireEvent.click(refreshButton)

    await waitFor(() => {
      expect(warningSpy).toHaveBeenCalledWith(
        '2 account(s) refreshed, 1 failed. First: user_bad: boom'
      )
    })
  })

  test('shows an error toast when every account fails to refresh', async () => {
    installApiFixtures({ withAccount: true })
    apiClient.post = vi.fn(async () => ({
      data: {
        success: true,
        data: {
          refreshed: 0,
          failed: [{ id: 9, name: 'user_bad', error: 'boom' }],
        },
      },
    }))
    const errorSpy = vi.spyOn(toast, 'error')
    renderPoolPage()

    const refreshButton = await screen.findByRole('button', {
      name: 'Update All Balances',
    })
    await waitFor(() => expect(refreshButton).toBeEnabled())
    fireEvent.click(refreshButton)

    await waitFor(() => {
      expect(errorSpy).toHaveBeenCalledWith('Refresh failed: user_bad: boom')
    })
  })
})
