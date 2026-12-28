import { queryOptions, useQuery } from '@tanstack/react-query'
import type { TFunction } from 'i18next'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { translateServerText } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { isEsseraAdmin, useEsseraAccount } from '../account'

type FundsStep = { threshold_percent: number; reached_at: string }

/** The customer's prepaid funds. A cycle begins with each payment. */
export type CustomerWallet = {
  currency: string
  balance: string
  overdraft: string
  available: string
  cycle_total: string
  cycle_started_at: string | null
  used_percent: number
  used_up: boolean
  steps: FundsStep[]
}

export type Billing = {
  /** `partner`: its partner pays. `limit`: a monthly limit and nothing paid in. */
  arrangement: 'prepaid' | 'partner' | 'limit'
  /** null before the first payment */
  wallet: CustomerWallet | null
  payment_reference: string | null
  payment_instructions: string
  warned_email: string | null
  webhooks_available: boolean
}

export type BillingEntry = {
  id: string
  kind:
    | 'top_up'
    | 'plan_grant'
    | 'plan_expiry'
    | 'adjustment'
    | 'refund'
    | 'reversal'
  amount: string
  currency: string
  created_at: string
}

export type FundsWebhook = {
  url: string | null
  updated_at: string | null
  latest: {
    threshold_percent: number
    created_at: string
    delivered_at: string | null
    attempts: number
    failure: string | null
  } | null
}

/** The webhook after a change; the signing key comes only when it is new. */
export type FundsWebhookSet = { url: string; signing_key: string | null }

export type BillingAnswer<T> = {
  success: boolean
  message?: string
  code?: string
  data?: T
}

/** The Gateway wants the admin to prove themselves before it changes billing. */
export const CONFIRM_SIGN_IN = 'ESSERA_CONFIRM_SIGN_IN'

// A refusal comes with a message for the person; a server failure is an error, and so is 401,
// so the session refresh still runs.
const answerRefusals = {
  validateStatus: (status: number) => status < 500 && status !== 401,
}

/** The Gateway's answer to a refused request, in the reader's language. */
export function billingMessage(
  t: TFunction,
  answer: BillingAnswer<unknown>
): string {
  if (!answer.message) return t('Data is temporarily unavailable')
  return translateServerText(t, answer.message)
}

async function read<T>(
  t: TFunction,
  path: string,
  params?: Record<string, number>
): Promise<T> {
  const res = await api.get<BillingAnswer<T>>(path, {
    params,
    ...answerRefusals,
  })
  if (!res.data.success || res.data.data === undefined) {
    throw new Error(billingMessage(t, res.data))
  }
  return res.data.data
}

const BILLING_QUERY_KEY = ['essera', 'billing'] as const
export const FUNDS_WEBHOOK_QUERY_KEY = ['essera', 'funds-webhook'] as const

export function billingQueryOptions(t: TFunction) {
  return queryOptions({
    queryKey: BILLING_QUERY_KEY,
    queryFn: () => read<Billing>(t, '/api/essera/billing'),
    staleTime: 30_000,
    refetchInterval: 60_000,
    meta: { errorToast: false },
  })
}

export function billingEntriesQueryOptions(
  t: TFunction,
  page: number,
  pageSize: number
) {
  return queryOptions({
    queryKey: ['essera', 'billing-entries', page, pageSize],
    queryFn: () =>
      read<{ items: BillingEntry[] | null; total: number }>(
        t,
        '/api/essera/billing/entries',
        { p: page, page_size: pageSize }
      ),
    placeholderData: (previous) => previous,
    meta: { errorToast: false },
  })
}

export function fundsWebhookQueryOptions(t: TFunction) {
  return queryOptions({
    queryKey: FUNDS_WEBHOOK_QUERY_KEY,
    queryFn: () => read<FundsWebhook>(t, '/api/essera/billing/webhook'),
    meta: { errorToast: false },
  })
}

/** The customer's billing, for its admin; not read for anyone else. */
export function useBilling(t: TFunction) {
  const role = useAuthStore((state) => state.auth.user?.role) ?? ROLE.GUEST
  const account = useEsseraAccount()
  return useQuery({
    ...billingQueryOptions(t),
    enabled: isEsseraAdmin(role, account),
  })
}

export async function setFundsWebhook(
  url: string
): Promise<BillingAnswer<FundsWebhookSet>> {
  const res = await api.put(
    '/api/essera/billing/webhook',
    { url },
    answerRefusals
  )
  return res.data
}

export async function renewFundsWebhookKey(): Promise<
  BillingAnswer<FundsWebhookSet>
> {
  const res = await api.post(
    '/api/essera/billing/webhook/signing-key',
    undefined,
    answerRefusals
  )
  return res.data
}

export async function removeFundsWebhook(): Promise<
  BillingAnswer<{ removed: true }>
> {
  const res = await api.delete('/api/essera/billing/webhook', answerRefusals)
  return res.data
}

export type ConfirmAnswer = BillingAnswer<{
  next?: 'code'
  expires_in?: number
  confirmed?: true
}>

/** Asks for a proof of identity: a code to the person's own email, or their password. */
export async function startConfirm(password?: string): Promise<ConfirmAnswer> {
  const res = await api.post(
    '/api/essera/confirm',
    password ? { password } : {},
    answerRefusals
  )
  return res.data
}

export async function continueConfirm(code: string): Promise<ConfirmAnswer> {
  const res = await api.post(
    '/api/essera/confirm/continue',
    { code },
    answerRefusals
  )
  return res.data
}
