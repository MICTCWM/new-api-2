import type { ColumnDef } from '@tanstack/react-table'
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

import { useDataTable } from '@/components/data-table'

import type { UsageLog } from '../../data/schema'
import { useColumnsByCategory } from '../../lib/columns'
import type { LogCategory } from '../../types'
import { UsageLogsMobileComfortList } from '../usage-logs-mobile-comfort'
import { UsageLogsProvider } from '../usage-logs-provider'

function Harness({
  logCategory,
  logs,
}: {
  logCategory: LogCategory
  logs: UsageLog[]
}) {
  const columns = useColumnsByCategory(logCategory, true)
  const { table } = useDataTable<Record<string, unknown>>({
    data: logs as unknown as Record<string, unknown>[],
    columns: columns as ColumnDef<Record<string, unknown>>[],
    initialPagination: { pageIndex: 0, pageSize: 20 },
  })

  return (
    <UsageLogsMobileComfortList
      table={table}
      logCategory={logCategory}
      isLoading={false}
    />
  )
}

function renderList(logCategory: LogCategory, logs: UsageLog[]) {
  render(
    <UsageLogsProvider>
      <Harness logCategory={logCategory} logs={logs} />
    </UsageLogsProvider>
  )
  return screen.getByTestId('usage-logs-mobile-comfort-list')
}

const COMMON_LOG: UsageLog = {
  id: 1,
  user_id: 2,
  created_at: 1_700_000_000,
  type: 2,
  content: 'A concise output preview',
  username: 'alice',
  token_name: 'mobile-key',
  model_name: 'gpt-5.4',
  quota: 12_000,
  prompt_tokens: 1200,
  completion_tokens: 340,
  use_time: 2.4,
  is_stream: true,
  channel: 62,
  channel_name: 'Command pool',
  token_id: 1,
  group: 'default',
  ip: '',
  other: JSON.stringify({ frt: 1500 }),
  request_id: 'req-1',
  upstream_request_id: '',
}

const SESSION_LOG: UsageLog = {
  ...COMMON_LOG,
  id: 2,
  request_id: 'req-2',
  type: 5,
  content: 'Created session sess-abc-123',
  other: JSON.stringify({
    op: {
      action: 'opencode.session.create',
      params: {
        session_id: 'sess-abc-123',
        event: 'create',
        channel_id: 62,
      },
    },
  }),
}

describe('UsageLogsMobileComfortList', () => {
  test('renders common usage rows without the tall card grid', () => {
    const list = renderList('common', [COMMON_LOG])

    expect(list).toBeInTheDocument()
    expect(screen.getByText('gpt-5.4')).toBeInTheDocument()
    expect(screen.getByText('alice')).toBeInTheDocument()
    expect(screen.getByText('mobile-key')).toBeInTheDocument()
    expect(screen.getByText('A concise output preview')).toBeInTheDocument()
    expect(list.querySelector('[role="listitem"]')).toHaveClass(
      'px-2.5',
      'py-2'
    )
  })

  test('renders session rows with event, session id and account details', () => {
    renderList('session', [SESSION_LOG])

    expect(screen.getByText('Created session')).toBeInTheDocument()
    expect(screen.getByText('sess-abc-123')).toBeInTheDocument()
    expect(screen.getByText('Created session sess-abc-123')).toBeInTheDocument()
  })
})
