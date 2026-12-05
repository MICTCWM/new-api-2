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
import { createFileRoute, redirect } from '@tanstack/react-router'

import { CommandGoPoolPage } from '@/features/channels/components/command-go/command-go-pool-page'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

type PoolPageSearch = { type?: number }

function validatePoolPageSearch(
  search: Record<string, unknown>
): PoolPageSearch {
  const type = Number(search.type)
  return Number.isInteger(type) && type > 0 ? { type } : {}
}

export const Route = createFileRoute(
  '/_authenticated/channels/pool/$channelId'
)({
  validateSearch: validatePoolPageSearch,
  beforeLoad: ({ params }) => {
    const { auth } = useAuthStore.getState()

    if (!auth.user || auth.user.role < ROLE.ADMIN) {
      throw redirect({ to: '/403' })
    }

    if (
      !hasPermission(
        auth.user,
        ADMIN_PERMISSION_RESOURCES.CHANNEL,
        ADMIN_PERMISSION_ACTIONS.READ
      )
    ) {
      throw redirect({ to: '/403' })
    }

    const channelId = Number(params.channelId)
    if (!Number.isInteger(channelId) || channelId <= 0) {
      throw redirect({ to: '/404' })
    }
  },
  component: RouteComponent,
})

function RouteComponent() {
  const { channelId } = Route.useParams()
  const { type } = Route.useSearch()
  return <CommandGoPoolPage channelId={Number(channelId)} channelType={type} />
}
