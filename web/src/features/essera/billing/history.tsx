import { useQuery } from '@tanstack/react-query'
import type { TFunction } from 'i18next'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { StaticDataTable } from '@/components/data-table'
import { Button } from '@/components/ui/button'
import { formatDateTimeObject } from '@/lib/time'
import { cn } from '@/lib/utils'

import { formatBalance } from '../account'
import { billingEntriesQueryOptions, type BillingEntry } from './api'

const PAGE_SIZE = 10

function kindLabel(t: TFunction, kind: BillingEntry['kind']): string {
  switch (kind) {
    case 'top_up':
      return t('Payment received')
    case 'plan_grant':
      return t('Plan credit')
    case 'plan_expiry':
      return t('Plan credit expired')
    case 'refund':
      return t('Refund')
    case 'reversal':
      return t('Payment returned')
    default:
      return t('Correction')
  }
}

/** What was paid into and taken out of the funds, newest first; usage is on Usage Logs. */
export function BillingHistory() {
  const { t } = useTranslation()
  const [page, setPage] = useState(1)
  const { data, isLoading, error } = useQuery(
    billingEntriesQueryOptions(t, page, PAGE_SIZE)
  )
  const entries = data?.items ?? []
  const pages = Math.max(1, Math.ceil((data?.total ?? 0) / PAGE_SIZE))

  let empty = t('No payments yet.')
  if (isLoading) empty = t('Loading...')
  if (error) empty = error.message

  return (
    <section className='grid gap-3'>
      <h3 className='text-sm font-semibold'>{t('Payment history')}</h3>
      <StaticDataTable
        data={entries}
        getRowKey={(entry) => entry.id}
        empty={entries.length === 0}
        emptyContent={
          <span className='text-muted-foreground text-sm'>{empty}</span>
        }
        columns={[
          {
            id: 'date',
            header: t('Date'),
            className: 'w-56',
            cell: (entry) => (
              <span className='num text-muted-foreground'>
                {formatDateTimeObject(new Date(entry.created_at))}
              </span>
            ),
          },
          {
            id: 'kind',
            header: t('Type'),
            cell: (entry) => kindLabel(t, entry.kind),
          },
          {
            id: 'amount',
            header: t('Amount'),
            className: 'w-40 text-right',
            cellClassName: 'text-right',
            cell: (entry) => (
              <span
                className={cn(
                  'num font-medium',
                  Number(entry.amount) > 0 && 'text-success'
                )}
              >
                {Number(entry.amount) > 0 ? '+' : ''}
                {formatBalance(entry.amount, entry.currency)}
              </span>
            ),
          },
        ]}
      />
      {pages > 1 && (
        <div className='flex items-center justify-end gap-2 text-xs'>
          <span className='text-muted-foreground num'>
            {t('Page {{page}} of {{pages}}', { page, pages })}
          </span>
          <Button
            variant='outline'
            size='sm'
            disabled={page <= 1}
            onClick={() => setPage(page - 1)}
          >
            {t('Previous')}
          </Button>
          <Button
            variant='outline'
            size='sm'
            disabled={page >= pages}
            onClick={() => setPage(page + 1)}
          >
            {t('Next')}
          </Button>
        </div>
      )}
    </section>
  )
}
