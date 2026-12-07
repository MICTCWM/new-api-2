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
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, test, vi } from 'vitest'

import type { ProxyNode, ProxyRule } from '../../types'
import { ProxyMobileView } from '../proxy-mobile-view'

const NODES: ProxyNode[] = [
  {
    name: 'HK-01',
    type: 'ss',
    server: 'hk.example.com',
    port: 8388,
    bindable: true,
  },
  {
    name: 'JP-relay',
    type: 'vmess',
    server: 'jp.example.com',
    port: 443,
    bindable: true,
    relay: true,
  },
  {
    name: 'Legacy',
    type: 'tuic',
    server: 'old.example.com',
    port: 8443,
    bindable: false,
  },
]

const RULE: ProxyRule = {
  id: '1',
  name: 'Command pool',
  channel_ids: [62, 63],
  account_ids: [8, 9],
  node: NODES[0],
  created_at: 0,
}

function renderView(nodes: ProxyNode[] = NODES) {
  const onEdit = vi.fn()
  const onDelete = vi.fn()
  render(
    <ProxyMobileView
      configured
      subscriptionUrl='https://sub.example.com/clash'
      fetchedAt={0}
      draftUrl=''
      onDraftUrlChange={() => undefined}
      savePending={false}
      refreshPending={false}
      clearPending={false}
      onSave={() => undefined}
      onRefresh={() => undefined}
      onClear={() => undefined}
      nodes={nodes}
      rules={[RULE]}
      loading={false}
      onEdit={onEdit}
      onDelete={onDelete}
    />
  )
  return { onEdit, onDelete }
}

describe('ProxyMobileView', () => {
  test('shows a compact summary and the configured subscription', () => {
    renderView()

    const view = screen.getByTestId('proxy-mobile-comfort-view')
    expect(view).toBeInTheDocument()
    expect(
      screen.getByText('https://sub.example.com/clash')
    ).toBeInTheDocument()
    expect(screen.getByText('Subscription configured')).toBeInTheDocument()
    const summary = screen.getByTestId('proxy-mobile-summary')
    expect(summary).toHaveTextContent(/3 nodes/)
    expect(summary).toHaveTextContent(/2 bindable/)
    expect(summary).toHaveTextContent(/1 rules/)
  })

  test('collapses long node lists and expands them on demand', () => {
    renderView()

    expect(screen.getByText('HK-01')).toBeInTheDocument()
    expect(screen.getByText('JP-relay')).toBeInTheDocument()
    expect(screen.queryByText('Legacy')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Show all 3 nodes' }))

    expect(screen.getByText('Legacy')).toBeInTheDocument()
    expect(screen.getByText('Protocol not supported')).toBeInTheDocument()
  })

  test('keeps the original edit and delete actions reachable', () => {
    const { onEdit, onDelete } = renderView()

    fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))

    expect(onEdit).toHaveBeenCalledWith(RULE)
    expect(onDelete).toHaveBeenCalledWith(RULE)
  })
})
