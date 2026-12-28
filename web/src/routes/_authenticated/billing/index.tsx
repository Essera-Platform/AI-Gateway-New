// Essera: a customer's admin sees its funds and how to top them up here.
import { createFileRoute, redirect } from '@tanstack/react-router'

import {
  esseraAccountQueryOptions,
  isEsseraAdmin,
} from '@/features/essera/account'
import { EsseraBilling } from '@/features/essera/billing'
import { statusQueryOptions } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

export const Route = createFileRoute('/_authenticated/billing/')({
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
  component: EsseraBilling,
})
