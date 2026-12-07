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
import { RotateCcw, Sparkles } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import type { MobileUiMode } from '@/hooks/use-mobile-ui-mode'
import { cn } from '@/lib/utils'

import { Button } from './ui/button'

/**
 * Two-option mobile presentation switch: the comfortable redesign or the
 * original layout. Sits beside the page title so a user can always get back.
 */
export function MobileUiModeSwitch(props: {
  value: MobileUiMode
  onChange: (mode: MobileUiMode) => void
}) {
  const { t } = useTranslation()
  const options: Array<{
    mode: MobileUiMode
    labelKey: string
    Icon: typeof Sparkles
  }> = [
    { mode: 'comfort', labelKey: 'Comfort', Icon: Sparkles },
    { mode: 'classic', labelKey: 'Original', Icon: RotateCcw },
  ]

  return (
    <div
      role='group'
      aria-label={t('Mobile view')}
      className='bg-muted/50 flex shrink-0 items-center gap-0.5 rounded-md p-0.5'
    >
      {options.map(({ mode, labelKey, Icon }) => {
        const selected = props.value === mode
        return (
          <Button
            key={mode}
            type='button'
            variant='ghost'
            size='xs'
            aria-pressed={selected}
            aria-label={t(labelKey)}
            title={t(labelKey)}
            className={cn(
              'h-7 gap-1 rounded-sm px-1.5 text-[10px] leading-none',
              selected
                ? 'bg-background text-foreground hover:bg-background shadow-xs'
                : 'text-muted-foreground hover:text-foreground'
            )}
            onClick={() => props.onChange(mode)}
          >
            <Icon className='size-3' aria-hidden='true' />
            {t(labelKey)}
          </Button>
        )
      })}
    </div>
  )
}
