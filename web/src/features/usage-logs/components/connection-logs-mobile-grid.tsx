import { Check } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type RefObject } from 'react'
import { useTranslation } from 'react-i18next'

import { dotColorMap } from '@/components/status-badge'
import { formatCompactNumber, formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import {
  CONNECTION_EMPTY_VALUE,
  getConnectionDisplayName,
  getConnectionPresentation,
} from '../lib/connection-log-display'
import type { ConnectionLogItem } from '../types'
import { ConnectionEmptyState } from './connection-log-parts'
import { useUsageLogsContext } from './usage-logs-provider'

/**
 * How often the tile snaps its total to the newest streamed value. The backend
 * republishes roughly every 100ms; painting every frame would restart the roll
 * before it lands, so the counter samples instead of chasing.
 */
const ROLL_INTERVAL_MS = 280
/**
 * The tile draws 12 bars. The backend keeps 24 real 100ms buckets, so one bar
 * is the sum of two buckets — a 200ms step across a 2.4s window.
 */
const CADENCE_BARS = 12
/** Two 100ms buckets at 48 tokens each already draw full height. */
const CADENCE_FULL_TOKENS = 96
/** Stable keys for the fixed bar strip; an index key is rejected by lint. */
const CADENCE_BAR_KEYS = Array.from(
  { length: CADENCE_BARS },
  (_, index) => `bar-${index}`
)

function barScale(tokens: number): number {
  if (tokens <= 0) return 0.06
  const ratio = Math.min(tokens, CADENCE_FULL_TOKENS) / CADENCE_FULL_TOKENS
  // Log easing keeps 1–4 token buckets visible while still leaving headroom
  // for a burst, the same trade-off the desktop beat strip makes.
  const eased = Math.log1p(ratio * 9) / Math.log1p(9)
  return 0.06 + 0.94 * eased
}

/**
 * Keeps the big tile number on a slow tick. Values arrive far faster than a
 * number can be read, so the visible total updates every ROLL_INTERVAL_MS and
 * each change replays a short slide (keyed remount). Outside an active stream
 * the exact total is shown at once, so a completed tile never animates.
 */
function useRollingOutput(value: number | null, active: boolean) {
  const [shown, setShown] = useState(value ?? 0)
  const [rollKey, setRollKey] = useState(0)
  const latest = useRef(value)
  const shownRef = useRef(value ?? 0)
  const hasValue = value != null

  useEffect(() => {
    latest.current = value
  }, [value])

  useEffect(() => {
    if (!hasValue) {
      shownRef.current = 0
      setShown(0)
      return
    }
    if (!active) {
      const settled = latest.current
      if (settled != null) {
        shownRef.current = settled
        setShown(settled)
      }
      return
    }
    // Catch up once immediately, then sample on the interval. Without this the
    // tile would read 0 for one tick after the first token arrives.
    const current = latest.current
    if (current != null && current !== shownRef.current) {
      shownRef.current = current
      setShown(current)
    }
    const timer = window.setInterval(() => {
      const target = latest.current
      if (target == null || target === shownRef.current) return
      shownRef.current = target
      setShown(target)
      setRollKey((key) => key + 1)
    }, ROLL_INTERVAL_MS)
    return () => window.clearInterval(timer)
  }, [active, hasValue])

  return { shown, rollKey }
}

/** 12 bars of real 100ms cadence, two buckets per bar. */
function ConnectionGridCadence(props: { cadence?: number[]; active: boolean }) {
  const bars = useMemo(() => {
    const out = Array.from({ length: CADENCE_BARS }, () => 0)
    const cadence = props.cadence
    if (!props.active || !cadence || cadence.length === 0) return out
    const start = Math.max(0, cadence.length - CADENCE_BARS * 2)
    for (let index = 0; index < CADENCE_BARS; index += 1) {
      const offset = start + index * 2
      out[index] = (cadence[offset] ?? 0) + (cadence[offset + 1] ?? 0)
    }
    return out
  }, [props.active, props.cadence])

  return (
    <span
      data-slot='connection-grid-cadence'
      className='flex h-5 w-full items-end gap-[2px]'
      aria-hidden='true'
    >
      {bars.map((tokens, index) => (
        <span
          key={CADENCE_BAR_KEYS[index]}
          data-slot='connection-grid-bar'
          className={cn(
            'bg-chart-1 h-full flex-1 origin-bottom rounded-[1px] transition-transform duration-200 ease-out motion-reduce:transition-none',
            props.active ? 'opacity-90' : 'opacity-0'
          )}
          style={{ transform: `scaleY(${barScale(tokens)})` }}
        />
      ))}
    </span>
  )
}

/**
 * One matrix cell: user and state on top, the live output total in the middle
 * with its cadence strip, input/output totals at the bottom. The whole cell is
 * the user button, so a tap opens the same profile dialog as the list layouts.
 */
function ConnectionLogsGridCell(props: {
  item: ConnectionLogItem
  now: number
}) {
  const { t } = useTranslation()
  const { sensitiveVisible, setSelectedUserId, setUserInfoDialogOpen } =
    useUsageLogsContext()
  const presentation = getConnectionPresentation(props.item, props.now, t)
  const name = getConnectionDisplayName(props.item, sensitiveVisible)
  const inputTokens = formatNumber(props.item.input_tokens)
  const outputTokens =
    props.item.output_tokens == null
      ? CONNECTION_EMPTY_VALUE
      : formatNumber(props.item.output_tokens)
  // Tiles are ~90px wide: full totals overflow, so the visible lines are
  // compact (1.2K) while the title/aria label keep the exact numbers.
  const compactInput = formatCompactNumber(props.item.input_tokens)
  const streaming = props.item.active && props.item.stream
  const hasOutput = props.item.output_tokens != null
  const { shown, rollKey } = useRollingOutput(
    props.item.output_tokens,
    streaming
  )
  const compactOutput = hasOutput
    ? formatCompactNumber(shown)
    : CONNECTION_EMPTY_VALUE
  const statusLabel = t(presentation.meta.mainKey)

  return (
    <button
      type='button'
      data-slot='connection-grid-cell'
      data-connection-request-id={props.item.request_id}
      aria-label={`${t('User')} ${name} ${statusLabel} ${t('Input')} ${inputTokens} ${t('Output')} ${outputTokens}`}
      className={cn(
        'bg-card animate-in fade-in-0 flex min-h-[8.5rem] min-w-0 flex-col justify-between gap-1 rounded-lg border px-2 py-1.5 text-left duration-300 motion-reduce:animate-none',
        !props.item.active && 'bg-muted/20'
      )}
      onClick={() => {
        setSelectedUserId(props.item.user_id)
        setUserInfoDialogOpen(true)
      }}
    >
      <span className='flex min-w-0 items-center gap-1'>
        <span
          className={cn(
            'size-1.5 shrink-0 rounded-full',
            dotColorMap[presentation.meta.variant],
            props.item.active && 'animate-pulse'
          )}
          aria-hidden='true'
        />
        <span className='min-w-0 flex-1 truncate text-[10px] leading-none font-medium'>
          {name}
        </span>
        {props.item.active ? null : (
          <Check className='text-success size-3 shrink-0' aria-hidden='true' />
        )}
      </span>

      <span className='flex min-w-0 flex-1 flex-col items-center justify-center gap-1'>
        <span className='relative flex h-7 w-full items-center justify-center overflow-hidden'>
          <span
            key={rollKey}
            data-slot='connection-grid-output'
            className={cn(
              'font-mono text-[19px] leading-none font-semibold tabular-nums',
              streaming && hasOutput && rollKey > 0 && 'connection-odo-roll'
            )}
          >
            {compactOutput}
          </span>
        </span>
        <ConnectionGridCadence
          cadence={props.item.output_cadence}
          active={streaming}
        />
      </span>

      <span className='flex min-w-0 items-baseline justify-between gap-1 font-mono text-[10px] leading-none tabular-nums'>
        <span className='inline-flex min-w-0 items-baseline gap-0.5'>
          <span className='text-muted-foreground' aria-hidden='true'>
            ↑
          </span>
          <span className='min-w-0 truncate'>{compactInput}</span>
        </span>
        <span className='text-muted-foreground inline-flex min-w-0 items-baseline gap-0.5'>
          <span aria-hidden='true'>↓</span>
          <span className='min-w-0 truncate'>{compactOutput}</span>
        </span>
      </span>
    </button>
  )
}

/**
 * Mobile matrix layout: every request on the current snapshot becomes one tile
 * of an auto-filling grid, so a hundred idle connections still fit on screen.
 * Active tiles roll their output total and expose the real 100ms cadence;
 * finished tiles stay static so only live traffic moves.
 */
export function ConnectionLogsMobileGrid(props: {
  rows: ConnectionLogItem[]
  now: number
  scrollAreaRef: RefObject<HTMLDivElement | null>
}) {
  return (
    <div className='flex min-h-0 flex-1 flex-col overflow-hidden rounded-lg border'>
      <div
        ref={props.scrollAreaRef}
        className='min-h-0 flex-1 overflow-y-auto overscroll-contain'
      >
        {props.rows.length === 0 ? (
          <div
            data-slot='connection-grid-empty'
            className='flex h-full items-center justify-center'
          >
            <ConnectionEmptyState />
          </div>
        ) : (
          <div
            data-slot='connection-grid'
            className='grid auto-rows-min grid-cols-[repeat(auto-fill,minmax(5rem,1fr))] gap-1.5 p-1.5'
          >
            {props.rows.map((item) => (
              <ConnectionLogsGridCell
                key={item.request_id}
                item={item}
                now={props.now}
              />
            ))}
          </div>
        )}
      </div>
    </div>
  )
}
