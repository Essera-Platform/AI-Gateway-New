// Essera: a customer's admin keeps the spend categories of its API keys here.
import { createFileRoute, redirect } from '@tanstack/react-router'

import {
  esseraAccountQueryOptions,
  isEsseraAdmin,
} from '@/features/essera/account'
import { EsseraSpendCategories } from '@/features/essera/categories'
import { statusQueryOptions } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

export const Route = createFileRoute('/_authenticated/spend-categories/')({
  beforeLoad: async ({ context }) => {
    const role = useAuthStore.getState().auth.user?.role
    try {
      const status = await context.queryClient.fetchQuery(statusQueryOptions)
      if (status?.essera_managed === true) {
        const account = await context.queryClient.fetchQuery(
          esseraAccountQueryOptions
        )
        if (isEsseraAdmin(role, account)) return
      }
    } catch {
      // refused below
    }
    throw redirect({ to: '/403' })
  },
  component: EsseraSpendCategories,
})
