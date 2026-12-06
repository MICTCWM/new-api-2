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
import { describe, expect, test, vi } from 'vitest'

import type {
  CommandcodeQuotaResponse,
  CommandcodeUSDConversion,
} from '../../../api'
import { CommandcodeQuotaDialog } from '../commandcode-quota-dialog'

vi.mock('@/components/dialog', () => ({
  Dialog: (props: { children: React.ReactNode }) => <div>{props.children}</div>,
}))

function reportResponse(
  usd: CommandcodeUSDConversion | null
): CommandcodeQuotaResponse {
  return {
    success: true,
    data: {
      credits: {
        monthly_credits: 69.4346148496,
        purchased_credits: 0,
        free_credits: 0,
        five_hour: { used: 0.5653851504, cap: 14, exceeded: false, reset_at: 0 },
        weekly: { used: 0.5653851504, cap: 35, exceeded: false, reset_at: 0 },
      },
      plan: {
        plan_id: 'individual-goat',
        name: 'GOAT',
        status: 'active',
        monthly_credits: 100,
        current_period_start: 0,
        current_period_end: 0,
        cancel_at_period_end: false,
      },
      usd,
    },
  }
}

describe('CommandcodeQuotaDialog monthly window', () => {
  test('shows the backend USD values instead of subtracting credits from dollars', () => {
    render(
      <CommandcodeQuotaDialog
        open
        onOpenChange={() => {}}
        response={reportResponse({
          model: 'deepseek/deepseek-v4.1-flash',
          usd_per_credit: 100 / 70,
          monthly: { cap_usd: 100, used_usd: 0.81, remaining_usd: 99.19 },
          five_hour: { used_usd: 0.81, cap_usd: 20 },
          weekly: { used_usd: 0.81, cap_usd: 50 },
        })}
      />
    )

    // 月度卡片刻度用后端美元值：0.81 / 100 USD，而不是 100 - 69.43 这类混单位值。
    expect(screen.getByText(/0\.81 \/ 100 USD/)).toBeVisible()
    expect(screen.queryByText(/30\.5/)).toBeNull()
  })

  test('hides the monthly progress bar when the backend cannot convert', () => {
    render(
      <CommandcodeQuotaDialog
        open
        onOpenChange={() => {}}
        response={reportResponse(null)}
      />
    )

    expect(screen.queryByText('Monthly Window')).toBeNull()
  })
})
