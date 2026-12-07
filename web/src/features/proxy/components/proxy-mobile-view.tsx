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
import { ChevronDown, Pencil, RefreshCw, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'

import { formatNodeAddress, isHttpUrl } from '../lib'
import type { ProxyNode, ProxyRule } from '../types'

type ProxyMobileViewProps = {
  configured: boolean
  subscriptionUrl: string
  fetchedAt: number
  draftUrl: string
  onDraftUrlChange: (value: string) => void
  savePending: boolean
  refreshPending: boolean
  clearPending: boolean
  onSave: () => void
  onRefresh: () => void
  onClear: () => void
  nodes: ProxyNode[]
  rules: ProxyRule[]
  loading: boolean
  onEdit: (rule: ProxyRule) => void
  onDelete: (rule: ProxyRule) => void
}

function formatFetchedAt(timestamp: number) {
  if (!timestamp) return '—'
  return new Date(timestamp * 1000).toLocaleString()
}

function MobileSubscription(props: ProxyMobileViewProps) {
  const { t } = useTranslation()

  return (
    <section className='bg-card rounded-lg border'>
      <div className='flex items-center gap-1.5 px-2.5 pt-2'>
        <h2 className='min-w-0 flex-1 text-[13px] leading-tight font-semibold'>
          {t('Proxy Subscription')}
        </h2>
        {props.configured && (
          <div className='flex shrink-0 items-center gap-0.5'>
            <Button
              type='button'
              variant='ghost'
              size='icon-sm'
              title={t('Refresh subscription')}
              aria-label={t('Refresh subscription')}
              disabled={props.refreshPending}
              onClick={props.onRefresh}
            >
              <RefreshCw
                className={cn('size-3', props.refreshPending && 'animate-spin')}
              />
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='icon-sm'
              className='text-muted-foreground hover:text-destructive'
              title={t('Clear subscription')}
              aria-label={t('Clear subscription')}
              disabled={props.clearPending}
              onClick={props.onClear}
            >
              <Trash2 className='size-3' />
            </Button>
          </div>
        )}
      </div>

      {props.configured ? (
        <div className='flex flex-col gap-1 px-2.5 pt-1 pb-2.5'>
          <p className='text-muted-foreground line-clamp-2 font-mono text-[10px] leading-snug break-all'>
            {props.subscriptionUrl}
          </p>
          <p className='text-muted-foreground/80 text-[10px]'>
            {t('Last pulled at')} {formatFetchedAt(props.fetchedAt)}
          </p>
        </div>
      ) : (
        <div className='flex flex-col gap-1.5 px-2.5 pt-1 pb-2.5'>
          <Input
            type='url'
            inputMode='url'
            autoCapitalize='none'
            autoCorrect='off'
            placeholder='https://example.com/clash/sub'
            value={props.draftUrl}
            onChange={(event) => props.onDraftUrlChange(event.target.value)}
            className='h-8 text-xs'
            aria-label={t('Subscription URL')}
          />
          <Button
            type='button'
            size='xs'
            className='w-full'
            disabled={props.savePending || !isHttpUrl(props.draftUrl)}
            onClick={props.onSave}
          >
            {props.savePending
              ? t('Saving and pulling...')
              : t('Save and pull')}
          </Button>
        </div>
      )}
    </section>
  )
}

function MobileNodes({
  nodes,
  loading,
}: {
  nodes: ProxyNode[]
  loading: boolean
}) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const hasMore = nodes.length > 2
  const visibleNodes = expanded ? nodes : nodes.slice(0, 2)

  return (
    <section className='bg-card rounded-lg border'>
      <div className='flex items-center gap-1.5 px-2.5 pt-2 pb-1'>
        <h2 className='min-w-0 flex-1 text-[13px] leading-tight font-semibold'>
          {t('Nodes')}
          <span className='text-muted-foreground ml-1 font-mono text-[10px] font-normal'>
            {nodes.length}
          </span>
        </h2>
      </div>

      {nodes.length === 0 ? (
        <p className='text-muted-foreground px-2.5 pb-2.5 text-[11px]'>
          {loading ? t('Loading...') : t('No nodes yet')}
        </p>
      ) : (
        <>
          <ul className='px-2.5'>
            {visibleNodes.map((node) => {
              let badge = (
                <Badge variant='secondary' className='shrink-0 text-[9px]'>
                  {t('Bindable')}
                </Badge>
              )
              if (!node.bindable) {
                badge = (
                  <Badge variant='outline' className='shrink-0 text-[9px]'>
                    {t('Protocol not supported')}
                  </Badge>
                )
              } else if (node.relay) {
                badge = (
                  <Badge variant='secondary' className='shrink-0 text-[9px]'>
                    {t('Xray relay')}
                  </Badge>
                )
              }

              return (
                <li
                  key={
                    node.share_url ??
                    `${node.name}-${node.type}-${node.server}-${node.port}`
                  }
                  className={cn(
                    'border-border/40 flex min-w-0 items-center gap-1.5 border-b py-1 last:border-b-0',
                    !node.bindable && 'opacity-55'
                  )}
                >
                  <div className='flex min-w-0 flex-1 flex-col leading-tight'>
                    <span className='truncate text-[12px] font-medium'>
                      {node.name || formatNodeAddress(node)}
                    </span>
                    <span className='text-muted-foreground truncate font-mono text-[10px]'>
                      {node.type} · {formatNodeAddress(node)}
                    </span>
                  </div>
                  {badge}
                </li>
              )
            })}
          </ul>
          {hasMore && (
            <Button
              type='button'
              variant='ghost'
              size='xs'
              className='text-muted-foreground h-7 w-full justify-center rounded-t-none border-t text-[10px]'
              onClick={() => setExpanded((value) => !value)}
            >
              <ChevronDown
                className={cn('size-3', expanded && 'rotate-180')}
                aria-hidden='true'
              />
              {expanded
                ? t('Show fewer nodes')
                : t('Show all {{count}} nodes', { count: nodes.length })}
            </Button>
          )}
        </>
      )}
    </section>
  )
}

function MobileRules({
  rules,
  loading,
  onEdit,
  onDelete,
}: {
  rules: ProxyRule[]
  loading: boolean
  onEdit: (rule: ProxyRule) => void
  onDelete: (rule: ProxyRule) => void
}) {
  const { t } = useTranslation()

  return (
    <section className='bg-card rounded-lg border'>
      <div className='flex items-center gap-1.5 px-2.5 pt-2 pb-1'>
        <h2 className='min-w-0 flex-1 text-[13px] leading-tight font-semibold'>
          {t('Rules')}
          <span className='text-muted-foreground ml-1 font-mono text-[10px] font-normal'>
            {rules.length}
          </span>
        </h2>
      </div>

      {rules.length === 0 ? (
        <p className='text-muted-foreground px-2.5 pb-2.5 text-[11px]'>
          {loading ? t('Loading...') : t('No rules yet')}
        </p>
      ) : (
        <ul className='px-2.5'>
          {rules.map((rule) => {
            const accountCount = rule.account_ids?.length ?? 0
            const channelLabel =
              accountCount > 0
                ? t('{{channels}} channels · {{accounts}} accounts', {
                    channels: rule.channel_ids.length,
                    accounts: accountCount,
                  })
                : t('{{count}} channels', {
                    count: rule.channel_ids.length,
                  })

            return (
              <li
                key={rule.id}
                className='border-border/40 flex min-w-0 items-center gap-1.5 border-b py-1.5 last:border-b-0'
              >
                <div className='flex min-w-0 flex-1 flex-col gap-0.5 leading-tight'>
                  <span className='truncate text-[12px] font-medium'>
                    {rule.name}
                  </span>
                  <span className='text-muted-foreground truncate text-[10px]'>
                    {channelLabel} ·{' '}
                    {rule.node?.name || formatNodeAddress(rule.node)}
                  </span>
                </div>
                <div className='flex shrink-0 items-center gap-0.5'>
                  <Button
                    type='button'
                    variant='ghost'
                    size='icon-sm'
                    title={t('Edit')}
                    aria-label={t('Edit')}
                    onClick={() => onEdit(rule)}
                  >
                    <Pencil className='size-3' />
                  </Button>
                  <Button
                    type='button'
                    variant='ghost'
                    size='icon-sm'
                    className='text-muted-foreground hover:text-destructive'
                    title={t('Delete')}
                    aria-label={t('Delete')}
                    onClick={() => onDelete(rule)}
                  >
                    <Trash2 className='size-3' />
                  </Button>
                </div>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}

/**
 * Compact mobile presentation for the proxy admin page. It keeps the same
 * actions as the desktop cards but drops the nested card headers and wide
 * tables that made the page feel cramped below 640px.
 */
export function ProxyMobileView(props: ProxyMobileViewProps) {
  const { t } = useTranslation()
  const bindableCount = props.nodes.filter((node) => node.bindable).length

  return (
    <div
      className='flex flex-col gap-2'
      data-testid='proxy-mobile-comfort-view'
    >
      <div
        className='text-muted-foreground flex items-center gap-1.5 px-0.5 text-[10px]'
        data-testid='proxy-mobile-summary'
      >
        <Badge variant={props.configured ? 'secondary' : 'outline'}>
          {props.configured
            ? t('Subscription configured')
            : t('No subscription')}
        </Badge>
        <span>
          {t('{{count}} nodes', { count: props.nodes.length })} ·{' '}
          {t('{{count}} bindable', { count: bindableCount })}
        </span>
        <span>·</span>
        <span>{t('{{count}} rules', { count: props.rules.length })}</span>
      </div>

      <MobileSubscription {...props} />
      <MobileNodes nodes={props.nodes} loading={props.loading} />
      <MobileRules
        rules={props.rules}
        loading={props.loading}
        onEdit={props.onEdit}
        onDelete={props.onDelete}
      />
    </div>
  )
}
