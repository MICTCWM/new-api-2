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
import { zodResolver } from '@hookform/resolvers/zod'
import { useQueries, useQuery } from '@tanstack/react-query'
import { ChevronDown } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Drawer,
  DrawerContent,
  DrawerDescription,
  DrawerFooter,
  DrawerHeader,
  DrawerTitle,
} from '@/components/ui/drawer'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { getChannels, getCommandGoAccounts } from '@/features/channels/api'
import {
  CHANNEL_TYPE_COMMAND,
  CHANNEL_TYPE_COMMAND_GO,
} from '@/features/channels/constants'
import { getCommandGoStatusConfig } from '@/features/channels/lib/command-go'
import { cn } from '@/lib/utils'

import {
  formatNodeAddress,
  PROXY_RULE_FORM_SCHEMA,
  type ProxyRuleFormValues,
} from '../lib'
import type { CreateProxyRuleParams, ProxyNode, ProxyRule } from '../types'

type RuleMutateDrawerProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  nodes: ProxyNode[]
  isPending: boolean
  /** 非 null 表示编辑该规则，否则为新建。 */
  editing: ProxyRule | null
  onSubmit: (params: CreateProxyRuleParams) => void
}

const EMPTY_CHANNELS: { id: number; name?: string; type: number }[] = []
const COMMAND_POOL_TYPES = new Set([
  CHANNEL_TYPE_COMMAND,
  CHANNEL_TYPE_COMMAND_GO,
])

/** 判断两个节点是否为同一节点：优先比较分享链接，回退到名称+协议+地址。 */
function isSameNode(a: ProxyNode, b: ProxyNode): boolean {
  if (a.share_url && b.share_url) return a.share_url === b.share_url
  return (
    a.name === b.name &&
    a.type === b.type &&
    a.server === b.server &&
    a.port === b.port
  )
}

/**
 * "New / Edit rule" drawer: name + channel multi-select + a single proxy node.
 *
 * Command / Command Go 聚合渠道额外提供号池账号下拉：勾选后这条规则只代理
 * 这些账号的 key，渠道级代理保持不动，未勾选的账号不受影响；不勾选则沿用
 * 历史行为（整条渠道代理）。账号列表按渠道懒加载，编辑时自动回填。
 */
export function RuleMutateDrawer(props: RuleMutateDrawerProps) {
  const { t } = useTranslation()
  const editing = props.editing
  const [expanded, setExpanded] = useState<Set<number>>(new Set())

  const form = useForm<ProxyRuleFormValues>({
    resolver: zodResolver(PROXY_RULE_FORM_SCHEMA),
    defaultValues: {
      name: '',
      channel_ids: [],
      account_ids: [],
      nodeIndex: -1,
    },
  })
  const accountIDs =
    useWatch({ control: form.control, name: 'account_ids' }) ?? []

  const channelsQuery = useQuery({
    queryKey: ['channels', 'proxy-rule-select'],
    queryFn: () => getChannels({ page_size: 1000 }),
    staleTime: 5 * 60 * 1000,
  })
  const channels = channelsQuery.data?.data?.items ?? EMPTY_CHANNELS
  const poolChannels = useMemo(
    () => channels.filter((channel) => COMMAND_POOL_TYPES.has(channel.type)),
    [channels]
  )

  // 号池账号只在抽屉打开时拉取；数量通常只有几个 Command 渠道。
  const accountQueries = useQueries({
    queries: poolChannels.map((channel) => ({
      queryKey: ['commandgo', 'accounts', channel.id],
      queryFn: () => getCommandGoAccounts(channel.id),
      enabled: props.open,
      staleTime: 60 * 1000,
      retry: false,
    })),
  })

  const {
    accountsByChannel,
    accountOwner,
    accountsLoading,
    accountsSettled,
  } = useMemo(() => {
    const byChannel = new Map<
      number,
      NonNullable<ReturnType<typeof buildAccountList>>
    >()
    const owner = new Map<number, number>()
    const loading = new Set<number>()
    let settled = true
    poolChannels.forEach((channel, index) => {
      const query = accountQueries[index]
      if (query?.isLoading) loading.add(channel.id)
      if (!query?.isSuccess) settled = false
      const accounts = buildAccountList(query?.data)
      byChannel.set(channel.id, accounts)
      for (const account of accounts) owner.set(account.id, channel.id)
    })
    return {
      accountsByChannel: byChannel,
      accountOwner: owner,
      accountsLoading: loading,
      accountsSettled: settled,
    }
  }, [accountQueries, poolChannels])

  // 编辑时若规则所选节点已不在订阅缓存里（订阅刷新后被移除），
  // 把该节点插到列表最前，保证当前选择可见且可保持。
  const displayNodes = useMemo(() => {
    if (!editing) return props.nodes
    const exists = props.nodes.some((node) => isSameNode(node, editing.node))
    return exists ? props.nodes : [editing.node, ...props.nodes]
  }, [props.nodes, editing])

  // 打开时按编辑目标重置表单；编辑时把已选节点定位到列表下标。
  useEffect(() => {
    if (!props.open) return
    if (!editing) {
      form.reset({ name: '', channel_ids: [], account_ids: [], nodeIndex: -1 })
      setExpanded(new Set())
      return
    }
    form.reset({
      name: editing.name,
      channel_ids: [...editing.channel_ids],
      account_ids: [...(editing.account_ids ?? [])],
      nodeIndex: -1,
    })
    // 有账号绑定的渠道自动展开，编辑时能直接看到勾选结果。
    const selectedAccountChannels = new Set<number>()
    for (const accountID of editing.account_ids ?? []) {
      const owner = accountOwner.get(accountID)
      if (owner !== undefined) selectedAccountChannels.add(owner)
    }
    if (
      selectedAccountChannels.size === 0 &&
      (editing.account_ids?.length ?? 0) > 0
    ) {
      // 账号列表尚未加载时，先展开所有已选聚合渠道，避免绑定状态不可见。
      editing.channel_ids.forEach((id) => {
        const channel = channels.find((item) => item.id === id)
        if (channel && COMMAND_POOL_TYPES.has(channel.type)) {
          selectedAccountChannels.add(id)
        }
      })
    }
    setExpanded(selectedAccountChannels)
    // nodeIndex 依赖 displayNodes，在 reset 后单独回填。
    const index = displayNodes.findIndex((node) =>
      isSameNode(node, editing.node)
    )
    if (index >= 0) {
      form.setValue('nodeIndex', index)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [props.open, editing])

  const toggleChannel = (
    fieldValue: number[],
    onChange: (value: number[]) => void,
    channelId: number,
    checked: boolean
  ) => {
    if (checked) {
      onChange(
        fieldValue.includes(channelId) ? fieldValue : [...fieldValue, channelId]
      )
      return
    }
    onChange(fieldValue.filter((id) => id !== channelId))
    // 渠道被取消时同步移除其账号绑定，避免提交跨渠道的账号。
    const currentAccounts = form.getValues('account_ids') ?? []
    const kept = currentAccounts.filter((accountID) => {
      const owner = accountOwner.get(accountID)
      return owner !== undefined && owner !== channelId
    })
    if (kept.length !== currentAccounts.length) {
      form.setValue('account_ids', kept, { shouldDirty: true })
    }
    setExpanded((previous) => {
      if (!previous.has(channelId)) return previous
      const next = new Set(previous)
      next.delete(channelId)
      return next
    })
  }

  const toggleAccount = (
    fieldValue: number[],
    onChange: (value: number[]) => void,
    accountID: number,
    checked: boolean
  ) => {
    if (checked) {
      onChange(
        fieldValue.includes(accountID) ? fieldValue : [...fieldValue, accountID]
      )
      return
    }
    onChange(fieldValue.filter((id) => id !== accountID))
  }

  let submitLabel = t('Create')
  if (editing) {
    submitLabel = props.isPending ? t('Saving...') : t('Save')
  } else if (props.isPending) {
    submitLabel = t('Creating...')
  }

  const renderAccountList = (
    accounts: ReturnType<typeof buildAccountList>,
    loading: boolean
  ) => {
    if (loading) {
      return (
        <p className='text-muted-foreground px-1 py-1 text-xs'>
          {t('Loading accounts...')}
        </p>
      )
    }
    if (accounts.length === 0) {
      return (
        <p className='text-muted-foreground px-1 py-1 text-xs'>
          {t('No accounts in this channel')}
        </p>
      )
    }
    return accounts.map((account) => {
      const statusConfig = getCommandGoStatusConfig(account.status)
      return (
        <label
          key={account.id}
          className='hover:bg-muted/50 flex cursor-pointer items-start gap-2 rounded px-1 py-1'
        >
          <Checkbox
            className='mt-0.5'
            checked={accountIDs.includes(account.id)}
            onCheckedChange={(next) =>
              toggleAccount(
                accountIDs,
                (value) =>
                  form.setValue('account_ids', value, { shouldDirty: true }),
                account.id,
                next === true
              )
            }
          />
          <span className='min-w-0 flex-1'>
            <span className='flex min-w-0 flex-wrap items-center gap-1.5'>
              <span className='truncate text-xs font-medium'>
                {account.name}
              </span>
              <StatusBadge
                label={t(statusConfig.labelKey)}
                variant={statusConfig.variant}
                size='sm'
                copyable={false}
              />
            </span>
            <span className='text-muted-foreground block truncate font-mono text-[11px]'>
              {account.key_mask}
            </span>
          </span>
        </label>
      )
    })
  }

  const handleSubmit = (values: ProxyRuleFormValues) => {
    const node = displayNodes[values.nodeIndex]
    if (!node) return
    // 账号列表加载完成后，剔除已删除账号与不属于所选渠道的绑定，避免提交被后端拒绝。
    const account_ids = accountsSettled
      ? values.account_ids.filter((accountID) => {
          const owner = accountOwner.get(accountID)
          return owner !== undefined && values.channel_ids.includes(owner)
        })
      : values.account_ids
    props.onSubmit({
      name: values.name,
      channel_ids: values.channel_ids,
      account_ids,
      node,
    })
  }

  return (
    <Drawer
      open={props.open}
      onOpenChange={props.onOpenChange}
      direction='right'
    >
      <DrawerContent className='w-full max-w-md sm:max-w-md'>
        <DrawerHeader>
          <DrawerTitle>
            {editing ? t('Edit Proxy Rule') : t('New Proxy Rule')}
          </DrawerTitle>
          <DrawerDescription>
            {t('Bind channels to a proxy node for this rule')}
          </DrawerDescription>
        </DrawerHeader>

        <Form {...form}>
          <form
            id='proxy-rule-form'
            onSubmit={form.handleSubmit(handleSubmit)}
            className='flex min-w-0 flex-col gap-4 px-4 pb-4'
          >
            <FormField
              control={form.control}
              name='name'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Rule Name')}</FormLabel>
                  <FormControl>
                    <Input
                      placeholder={t('proxy rule name')}
                      value={field.value}
                      onChange={field.onChange}
                      onBlur={field.onBlur}
                      name={field.name}
                      ref={field.ref}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />

            <FormField
              control={form.control}
              name='channel_ids'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Channels')}</FormLabel>
                  <div className='border-input grid max-h-72 gap-1 overflow-y-auto rounded-md border p-2'>
                    {channels.length === 0 ? (
                      <p className='text-muted-foreground px-1 py-1 text-xs'>
                        {channelsQuery.isLoading
                          ? t('Loading...')
                          : t('No channels found')}
                      </p>
                    ) : (
                      channels.map((channel) => {
                        const pool = COMMAND_POOL_TYPES.has(channel.type)
                        const checked = field.value.includes(channel.id)
                        const channelAccounts =
                          accountsByChannel.get(channel.id) ?? []
                        const selectedAccounts = accountIDs.filter(
                          (accountID) =>
                            accountOwner.get(accountID) === channel.id
                        )
                        const isExpanded = expanded.has(channel.id)
                        const isLoadingAccounts = accountsLoading.has(
                          channel.id
                        )
                        return (
                          <div key={channel.id} className='min-w-0'>
                            <div className='hover:bg-muted/50 flex items-center gap-2 rounded px-1 py-1 text-sm'>
                              <label className='flex min-w-0 flex-1 cursor-pointer items-center gap-2'>
                                <Checkbox
                                  checked={checked}
                                  onCheckedChange={(next) =>
                                    toggleChannel(
                                      field.value,
                                      field.onChange,
                                      channel.id,
                                      next === true
                                    )
                                  }
                                  disabled={channelsQuery.isLoading}
                                />
                                <span className='min-w-0 flex-1 truncate'>
                                  {channel.name ?? ''} (ID: {channel.id})
                                </span>
                              </label>
                              {pool && checked && (
                                <button
                                  type='button'
                                  className={cn(
                                    'text-muted-foreground hover:text-foreground flex flex-shrink-0 items-center gap-1 rounded px-1.5 py-0.5 text-xs transition-colors',
                                    selectedAccounts.length > 0 &&
                                      'text-primary'
                                  )}
                                  aria-expanded={isExpanded}
                                  aria-controls={`proxy-rule-accounts-${channel.id}`}
                                  onClick={() =>
                                    setExpanded((previous) => {
                                      const next = new Set(previous)
                                      if (next.has(channel.id)) {
                                        next.delete(channel.id)
                                      } else {
                                        next.add(channel.id)
                                      }
                                      return next
                                    })
                                  }
                                >
                                  <span>
                                    {selectedAccounts.length > 0
                                      ? t('{{count}} accounts proxied', {
                                          count: selectedAccounts.length,
                                        })
                                      : t('All accounts')}
                                  </span>
                                  <ChevronDown
                                    className={cn(
                                      'size-3.5 transition-transform',
                                      isExpanded && 'rotate-180'
                                    )}
                                  />
                                </button>
                              )}
                            </div>
                            {pool && checked && isExpanded && (
                              <div
                                id={`proxy-rule-accounts-${channel.id}`}
                                className='border-border/60 bg-muted/20 mt-1 ml-6 grid max-h-48 gap-0.5 overflow-y-auto rounded border p-1.5'
                              >
                                <p className='text-muted-foreground px-1 pb-1 text-[11px]'>
                                  {t(
                                    'Only the selected accounts use this rule proxy; leave empty to proxy the whole channel.'
                                  )}
                                </p>
                                {renderAccountList(
                                  channelAccounts,
                                  isLoadingAccounts
                                )}
                              </div>
                            )}
                          </div>
                        )
                      })
                    )}
                  </div>
                  <FormMessage />
                </FormItem>
              )}
            />

            <FormField
              control={form.control}
              name='nodeIndex'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Proxy Node')}</FormLabel>
                  {displayNodes.length === 0 ? (
                    <p className='text-muted-foreground px-1 py-1 text-xs'>
                      {t('No proxy nodes available')}
                    </p>
                  ) : (
                    <RadioGroup
                      className='border-input grid max-h-48 gap-1 overflow-y-auto rounded-md border p-2'
                      value={String(field.value)}
                      onValueChange={(value) => {
                        if (value !== null) field.onChange(Number(value))
                      }}
                    >
                      {displayNodes.map((node, index) => {
                        const unsupported = !node.bindable
                        const isEditingNode =
                          editing !== null && isSameNode(node, editing.node)
                        return (
                          <label
                            key={
                              node.share_url ||
                              `${node.name}|${node.type}|${node.server}|${node.port}`
                            }
                            className={`flex cursor-pointer items-center gap-2 rounded px-1 py-1 text-sm ${
                              unsupported
                                ? 'cursor-not-allowed opacity-60'
                                : 'hover:bg-muted/50'
                            }`}
                          >
                            <RadioGroupItem
                              value={String(index)}
                              disabled={unsupported}
                            />
                            <span className='min-w-0 flex-1'>
                              <span className='block truncate font-medium'>
                                {node.name || formatNodeAddress(node)}
                                {isEditingNode && (
                                  <span className='text-muted-foreground ml-1 text-xs'>
                                    ({t('Current')})
                                  </span>
                                )}
                              </span>
                              <span className='text-muted-foreground block truncate text-xs'>
                                {node.type} · {formatNodeAddress(node)}
                              </span>
                            </span>
                            {unsupported && (
                              <span className='text-muted-foreground flex-shrink-0 text-xs'>
                                {t('Protocol not supported')}
                              </span>
                            )}
                          </label>
                        )
                      })}
                    </RadioGroup>
                  )}
                  <FormMessage />
                </FormItem>
              )}
            />
          </form>
        </Form>

        <DrawerFooter>
          <Button
            variant='outline'
            onClick={() => props.onOpenChange(false)}
            disabled={props.isPending}
          >
            {t('Cancel')}
          </Button>
          <Button
            type='submit'
            form='proxy-rule-form'
            disabled={props.isPending}
          >
            {submitLabel}
          </Button>
        </DrawerFooter>
      </DrawerContent>
    </Drawer>
  )
}

function buildAccountList(
  response: Awaited<ReturnType<typeof getCommandGoAccounts>> | undefined
) {
  return response?.data?.accounts ?? []
}
