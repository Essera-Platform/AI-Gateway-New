import { Link, useLocation } from '@tanstack/react-router'
import { TriangleAlert } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { cn } from '@/lib/utils'

import { useBilling } from './api'
import { fundsState } from './funds-state'

/** Above every page, for the customer's admin, once the funds need a top-up. */
export function FundsBanner() {
  const { t } = useTranslation()
  const pathname = useLocation({ select: (location) => location.pathname })
  const { data } = useBilling(t)
  const state = fundsState(data)
  if (state === 'none' || state === 'healthy' || pathname === '/billing') {
    return null
  }

  let words = t(
    'Your funds have run out. New requests are refused until a payment arrives.'
  )
  if (state === 'awaiting') {
    words = t('Your requests are served once your first payment arrives.')
  }
  if (state === 'low') {
    words = t(
      '{{percent}}% of your funds are used. Top up to keep your requests running.',
      { percent: data?.wallet?.used_percent ?? 0 }
    )
  }
  return (
    <div
      role='status'
      className={cn(
        'flex shrink-0 flex-wrap items-center gap-x-2.5 gap-y-1 border-b px-3 py-2 text-[13px] font-medium sm:px-6',
        state === 'out'
          ? 'border-destructive/30 bg-destructive/10 text-destructive'
          : 'border-warning/30 bg-warning/10 text-warning'
      )}
    >
      <TriangleAlert className='size-4 shrink-0' aria-hidden='true' />
      <span className='min-w-0'>{words}</span>
      <Link to='/billing' className='underline underline-offset-3'>
        {t('Open Billing')}
      </Link>
    </div>
  )
}
