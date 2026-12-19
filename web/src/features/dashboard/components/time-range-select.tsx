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
import { Calendar } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { DASHBOARD_TIME_RANGE_OPTIONS } from '@/features/dashboard/constants'
import type { DashboardTimeRangePreset } from '@/features/dashboard/types'

interface DashboardTimeRangeSelectProps {
  value?: DashboardTimeRangePreset
  onChange: (value: DashboardTimeRangePreset) => void
}

export function DashboardTimeRangeSelect(props: DashboardTimeRangeSelectProps) {
  const { t } = useTranslation()
  const selectedValue = props.value ?? 'custom'
  const items = [
    ...DASHBOARD_TIME_RANGE_OPTIONS.map((option) => ({
      value: option.value,
      label: t(option.label),
    })),
    ...(props.value === undefined
      ? [{ value: 'custom', label: t('Custom Time Range') }]
      : []),
  ]

  return (
    <div className='flex items-center gap-1.5'>
      <span className='text-muted-foreground hidden text-xs font-medium whitespace-nowrap sm:inline'>
        {t('Statistics range')}
      </span>
      <Select
        items={items}
        value={selectedValue}
        onValueChange={(value) => {
          if (value && value !== 'custom') {
            props.onChange(value as DashboardTimeRangePreset)
          }
        }}
      >
        <SelectTrigger
          size='sm'
          aria-label={t('Statistics range')}
          className='min-w-24'
        >
          <Calendar className='text-muted-foreground size-3.5' />
          <SelectValue placeholder={t('Statistics range')} />
        </SelectTrigger>
        <SelectContent alignItemWithTrigger={false}>
          <SelectGroup>
            {DASHBOARD_TIME_RANGE_OPTIONS.map((option) => (
              <SelectItem key={option.value} value={option.value}>
                {t(option.label)}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
    </div>
  )
}
