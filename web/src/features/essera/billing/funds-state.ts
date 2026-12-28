import type { Billing } from './api'

/** How the customer's funds stand; `none` when nothing about them needs saying. */
export type FundsState = 'none' | 'awaiting' | 'healthy' | 'low' | 'out'

/** The Console's first warning step. */
const LOW_PERCENT = 80

export function fundsState(billing: Billing | undefined): FundsState {
  if (!billing || billing.arrangement !== 'prepaid') return 'none'
  if (!billing.wallet) return 'awaiting'
  if (billing.wallet.used_up) return 'out'
  return billing.wallet.used_percent >= LOW_PERCENT ? 'low' : 'healthy'
}
