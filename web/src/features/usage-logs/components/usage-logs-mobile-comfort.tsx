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
import { flexRender, type Cell, type Table } from '@tanstack/react-table'
import { Database } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import {
  dotColorMap,
  textColorMap,
  type StatusVariant,
} from '@/components/status-badge'
import { Avatar, AvatarFallback } from '@/components/ui/avatar'
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from '@/components/ui/empty'
import { Skeleton } from '@/components/ui/skeleton'
import { getUserAvatarFallback, getUserAvatarStyle } from '@/lib/avatar'
import { formatTimestampToDate, formatUseTime } from '@/lib/format'
import { cn } from '@/lib/utils'

import { LOG_TYPE_ENUM } from '../constants'
import type { UsageLog } from '../data/schema'
import {
  getFirstResponseTimeColor,
  getResponseTimeColor,
  getSessionEventRowClass,
  parseLogOther,
} from '../lib/format'
import { sessionEventMapper } from '../lib/mappers'
import {
  getLogTypeConfig,
  isDisplayableLogType,
  isTimingLogType,
} from '../lib/utils'
import type { LogCategory } from '../types'
import { useUsageLogsContext } from './usage-logs-provider'

const logTypeRowTint: Record<number, string> = {
  [LOG_TYPE_ENUM.ERROR]: 'bg-rose-50/40 dark:bg-rose-950/20',
  [LOG_TYPE_ENUM.REFUND]: 'bg-blue-50/30 dark:bg-blue-950/15',
  [LOG_TYPE_ENUM.SESSION]: 'bg-indigo-50/30 dark:bg-indigo-950/15',
}

interface UsageLogsMobileComfortListProps<TData> {
  table: Table<TData>
  isLoading?: boolean
  emptyTitle?: string
  emptyDescription?: string
  logCategory: LogCategory
}

function CellValue<TData>({
  cell,
  className,
  primaryOnly = false,
}: {
  cell?: Cell<TData, unknown>
  className?: string
  primaryOnly?: boolean
}) {
  if (!cell) return null
  return (
    <div
      className={cn(
        'min-w-0 overflow-hidden leading-tight [&_button]:max-w-full [&_span]:max-w-full',
        primaryOnly &&
          '[&_.flex-col]:min-w-0 [&_.flex-col>*:not(:first-child)]:hidden',
        className
      )}
    >
      {flexRender(cell.column.columnDef.cell, cell.getContext())}
    </div>
  )
}

function formatShortTime(timestamp: unknown) {
  if (typeof timestamp !== 'number') return '-'
  const formatted = formatTimestampToDate(timestamp)
  return formatted === '-' ? formatted : formatted.slice(5)
}

function ComfortUser({ log }: { log: UsageLog }) {
  const { sensitiveVisible, setSelectedUserId, setUserInfoDialogOpen } =
    useUsageLogsContext()

  if (!log.username) return null

  return (
    <button
      type='button'
      className='flex max-w-[9rem] min-w-0 items-center gap-1 text-left'
      onClick={(event) => {
        event.stopPropagation()
        setSelectedUserId(log.user_id)
        setUserInfoDialogOpen(true)
      }}
    >
      <Avatar className='size-4 shrink-0'>
        <AvatarFallback
          className={cn(
            'text-[9px] font-semibold',
            !sensitiveVisible && 'bg-muted text-muted-foreground'
          )}
          style={
            sensitiveVisible ? getUserAvatarStyle(log.username) : undefined
          }
        >
          {sensitiveVisible ? getUserAvatarFallback(log.username) : '•'}
        </AvatarFallback>
      </Avatar>
      <span className='text-foreground/80 truncate text-[11px]'>
        {sensitiveVisible ? log.username : '••••'}
      </span>
    </button>
  )
}

function TokenCounts({ log }: { log: UsageLog }) {
  if (!isDisplayableLogType(log.type)) return null
  const promptTokens = log.prompt_tokens || 0
  const completionTokens = log.completion_tokens || 0
  if (promptTokens === 0 && completionTokens === 0) return null

  return (
    <span
      className='text-muted-foreground font-mono text-[10px] whitespace-nowrap tabular-nums'
      title={`${promptTokens.toLocaleString()} prompt / ${completionTokens.toLocaleString()} completion`}
    >
      <span aria-hidden='true'>↑</span>
      {promptTokens.toLocaleString()}
      <span className='text-muted-foreground/50 mx-1' aria-hidden='true'>
        /
      </span>
      <span aria-hidden='true'>↓</span>
      {completionTokens.toLocaleString()}
    </span>
  )
}

function TimingSummary({ log }: { log: UsageLog }) {
  if (!isTimingLogType(log.type)) return null
  const other = parseLogOther(log.other)
  const useTime = log.use_time || 0
  const frtSeconds =
    log.is_stream && other?.frt != null && other.frt > 0
      ? other.frt / 1000
      : null
  const durationVariant = getResponseTimeColor(useTime, log.completion_tokens)
  const frtVariant =
    frtSeconds == null ? null : getFirstResponseTimeColor(frtSeconds)

  return (
    <span className='text-muted-foreground flex items-center gap-1.5 text-[10px] whitespace-nowrap'>
      {frtSeconds != null && frtVariant != null && (
        <span className='flex items-center gap-1'>
          <span
            aria-hidden='true'
            className={cn('size-1 rounded-full', dotColorMap[frtVariant])}
          />
          <span className={textColorMap[frtVariant]}>
            {formatUseTime(frtSeconds)}
          </span>
        </span>
      )}
      <span className='flex items-center gap-1'>
        <span
          aria-hidden='true'
          className={cn('size-1 rounded-full', dotColorMap[durationVariant])}
        />
        <span className={textColorMap[durationVariant]}>
          {formatUseTime(useTime)}
        </span>
      </span>
    </span>
  )
}

function DetailsPreview<TData>({
  cell,
  label,
}: {
  cell?: Cell<TData, unknown>
  label: string
}) {
  if (!cell) return null
  return (
    <div className='flex min-w-0 items-baseline gap-1 text-[10px]'>
      <span className='text-muted-foreground/60 shrink-0'>{label}</span>
      <CellValue
        cell={cell}
        className='min-w-0 flex-1 [&_button]:block [&_span]:line-clamp-1 [&_span]:text-[10px] [&_span]:leading-tight'
      />
    </div>
  )
}

function CommonComfortRow<TData>({
  cells,
}: {
  cells: Map<string, Cell<TData, unknown>>
}) {
  const { t } = useTranslation()
  const log = cells.get('created_at')?.row.original as UsageLog | undefined
  if (!log) return null

  const typeConfig = getLogTypeConfig(log.type ?? LOG_TYPE_ENUM.UNKNOWN)
  const typeVariant = typeConfig.color as StatusVariant

  return (
    <div className='flex flex-col gap-1'>
      <div className='flex min-w-0 items-center gap-1.5'>
        <span className='text-muted-foreground shrink-0 font-mono text-[10px] tabular-nums'>
          {formatShortTime(log.created_at)}
        </span>
        <span
          className={cn(
            'inline-flex shrink-0 items-center gap-1 text-[10px]',
            textColorMap[typeVariant]
          )}
        >
          <span
            aria-hidden='true'
            className={cn('size-1 rounded-full', dotColorMap[typeVariant])}
          />
          {t(typeConfig.label)}
        </span>
        <CellValue cell={cells.get('model_name')} className='min-w-0 flex-1' />
        <CellValue
          cell={cells.get('quota')}
          className='shrink-0 text-right [&_.flex-col]:items-end'
        />
      </div>

      <div className='text-muted-foreground flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-[10px] leading-tight'>
        <ComfortUser log={log} />
        <CellValue
          cell={cells.get('token_name')}
          primaryOnly
          className='max-w-[7rem] [&_span]:text-[10px]'
        />
        <CellValue
          cell={cells.get('channel')}
          primaryOnly
          className='max-w-[6rem] [&_span]:text-[10px]'
        />
        <TokenCounts log={log} />
      </div>

      <div className='flex min-w-0 items-center gap-2'>
        <TimingSummary log={log} />
        <DetailsPreview cell={cells.get('content')} label={t('Details')} />
      </div>
    </div>
  )
}

function readSessionField(
  other: ReturnType<typeof parseLogOther>,
  key: string
): string | number | undefined {
  const fromParams = other?.op?.params?.[key]
  if (typeof fromParams === 'string' && fromParams !== '') return fromParams
  if (typeof fromParams === 'number' && Number.isFinite(fromParams)) {
    return fromParams
  }
  const adminInfo = other?.admin_info as Record<string, unknown> | undefined
  const fromAdmin = adminInfo?.[key]
  if (typeof fromAdmin === 'string' && fromAdmin !== '') return fromAdmin
  if (typeof fromAdmin === 'number' && Number.isFinite(fromAdmin)) {
    return fromAdmin
  }
  return undefined
}

function SessionEventBadge({ log }: { log: UsageLog }) {
  const { t } = useTranslation()
  const other = parseLogOther(log.other)
  const token = String(
    readSessionField(other, 'event') ??
      other?.op?.action?.replace(/^opencode\.session\./, '') ??
      ''
  )
  if (!token) return null
  const label = sessionEventMapper.getLabel(token, token)
  const variant = sessionEventMapper.getVariant(token) ?? 'neutral'

  return (
    <span
      className={cn(
        'inline-flex shrink-0 items-center gap-1 text-[10px] font-medium',
        textColorMap[variant]
      )}
    >
      <span
        aria-hidden='true'
        className={cn('size-1 rounded-full', dotColorMap[variant])}
      />
      {t(label)}
    </span>
  )
}

function SessionComfortRow<TData>({
  cells,
}: {
  cells: Map<string, Cell<TData, unknown>>
}) {
  const { t } = useTranslation()
  const log = cells.get('created_at')?.row.original as UsageLog | undefined
  if (!log) return null

  return (
    <div className='flex flex-col gap-1'>
      <div className='flex min-w-0 items-center gap-1.5'>
        <SessionEventBadge log={log} />
        <CellValue
          cell={cells.get('session_id')}
          primaryOnly
          className='min-w-0 flex-1 [&_span]:text-[10px]'
        />
        <span className='text-muted-foreground shrink-0 font-mono text-[10px] tabular-nums'>
          {formatShortTime(log.created_at)}
        </span>
      </div>

      <div className='text-muted-foreground flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-[10px] leading-tight'>
        <ComfortUser log={log} />
        <CellValue
          cell={cells.get('channel')}
          className='max-w-[9rem] [&_.flex-col]:max-w-none [&_span]:text-[10px] [&_span]:leading-tight'
        />
        <CellValue
          cell={cells.get('model_name')}
          className='max-w-[8rem] [&_span]:text-[10px]'
        />
        <CellValue
          cell={cells.get('group')}
          className='max-w-[6rem] [&_span]:text-[10px]'
        />
      </div>

      <DetailsPreview cell={cells.get('content')} label={t('Details')} />
    </div>
  )
}

function ComfortSkeleton() {
  return (
    <div className='border-border/50 bg-card overflow-hidden rounded-lg border'>
      {[1, 2, 3, 4, 5].map((index) => (
        <div
          key={index}
          className='border-border/40 flex flex-col gap-1.5 border-b px-2.5 py-2 last:border-b-0'
        >
          <div className='flex items-center gap-2'>
            <Skeleton className='h-3 w-20 rounded' />
            <Skeleton className='h-3 flex-1 rounded' />
            <Skeleton className='h-3 w-10 rounded' />
          </div>
          <Skeleton className='h-3 w-3/4 rounded' />
        </div>
      ))}
    </div>
  )
}

export function UsageLogsMobileComfortList<TData>({
  table,
  isLoading = false,
  emptyTitle,
  emptyDescription,
  logCategory,
}: UsageLogsMobileComfortListProps<TData>) {
  const { t } = useTranslation()
  const resolvedEmptyTitle = emptyTitle ?? t('No Logs Found')
  const resolvedEmptyDescription =
    emptyDescription ??
    t('No usage logs available. Logs will appear here once API calls are made.')

  if (isLoading) return <ComfortSkeleton />

  const rows = table.getRowModel().rows
  if (!rows || rows.length === 0) {
    return (
      <div className='rounded-lg border p-6'>
        <Empty className='border-none p-0'>
          <EmptyHeader>
            <EmptyMedia variant='icon'>
              <Database className='size-6' />
            </EmptyMedia>
            <EmptyTitle>{resolvedEmptyTitle}</EmptyTitle>
            <EmptyDescription>{resolvedEmptyDescription}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      </div>
    )
  }

  return (
    <div
      role='list'
      className='border-border/50 bg-card overflow-hidden rounded-lg border'
      data-testid='usage-logs-mobile-comfort-list'
    >
      {rows.map((row) => {
        const cells = new Map(
          row.getVisibleCells().map((cell) => [cell.column.id, cell])
        )
        const log = row.original as Record<string, unknown>
        const other = parseLogOther((log.other as string) ?? '')
        let tintClass = ''
        if (logCategory === 'session') {
          tintClass = getSessionEventRowClass(other)
        } else if (typeof log.type === 'number') {
          tintClass = logTypeRowTint[log.type] ?? ''
        }

        return (
          <div
            role='listitem'
            key={row.id}
            className={cn(
              'border-border/40 border-b border-l-2 border-l-transparent px-2.5 py-2 last:border-b-0',
              tintClass
            )}
          >
            {logCategory === 'session' ? (
              <SessionComfortRow cells={cells} />
            ) : (
              <CommonComfortRow cells={cells} />
            )}
          </div>
        )
      })}
    </div>
  )
}
