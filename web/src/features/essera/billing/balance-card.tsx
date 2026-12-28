import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'
import { Card, CardContent } from '@/components/ui/card'
import { formatDateTimeObject } from '@/lib/time'
import { cn } from '@/lib/utils'

import { formatBalance } from '../account'
import { NumberValue } from '../brand/number-value'
import type { Billing, CustomerWallet } from './api'
import { fundsState, type FundsState } from './funds-state'

const STEPS = [80, 90, 95]

const BAR: Record<FundsState, string> = {
  none: 'bg-primary',
  awaiting: 'bg-primary',
  healthy: 'bg-primary',
  low: 'bg-warning',
  out: 'bg-destructive',
}

function UsedBar(props: { wallet: CustomerWallet; state: FundsState }) {
  const { t } = useTranslation()
  const percent = props.wallet.used_percent
  return (
    <div className='grid gap-1.5'>
      <div
        role='progressbar'
        aria-label={t('Funds used')}
        aria-valuenow={percent}
        aria-valuemin={0}
        aria-valuemax={100}
        className='bg-muted relative h-2.5 overflow-hidden rounded-full'
      >
        <div
          className={cn('h-full rounded-full', BAR[props.state])}
          style={{ width: `${percent}%` }}
        />
        {STEPS.map((step) => (
          <span
            key={step}
            aria-hidden='true'
            className='bg-background absolute inset-y-0 w-0.5'
            style={{ left: `${step}%` }}
          />
        ))}
      </div>
      <div className='text-muted-foreground flex flex-wrap justify-between gap-x-4 text-xs'>
        <span className='num'>{t('{{percent}}% used', { percent })}</span>
        <span>{t('We email you at 80%, 90%, 95% and when they run out.')}</span>
      </div>
    </div>
  )
}

/** What is left of the customer's funds and how much of the latest cycle is spent. */
export function BalanceCard(props: { billing: Billing }) {
  const { t } = useTranslation()
  const { wallet } = props.billing
  const state = fundsState(props.billing)
  const labels = {
    none: null,
    awaiting: { label: t('Awaiting payment'), variant: 'warning' as const },
    healthy: { label: t('Active'), variant: 'success' as const },
    low: { label: t('Running low'), variant: 'warning' as const },
    out: { label: t('Used up'), variant: 'danger' as const },
  }
  const badge = labels[state]
  const overdraft = Number(wallet?.overdraft ?? 0) > 0

  return (
    <Card className='py-5'>
      <CardContent className='grid gap-4 px-5'>
        <div className='flex items-center justify-between gap-3'>
          <span className='text-muted-foreground text-xs font-semibold'>
            {t('Available to spend')}
          </span>
          {badge && <StatusBadge {...badge} copyable={false} showDot />}
        </div>
        {wallet ? (
          <>
            <div className='text-3xl font-extrabold tracking-tight'>
              <NumberValue
                value={formatBalance(wallet.available, wallet.currency)}
              />
            </div>
            <UsedBar wallet={wallet} state={state} />
            <dl className='grid gap-x-6 gap-y-1.5 text-[13px] sm:grid-cols-2'>
              <div className='flex justify-between gap-3'>
                <dt className='text-muted-foreground'>
                  {t('After the last top-up')}
                </dt>
                <dd className='num font-medium'>
                  {formatBalance(wallet.cycle_total, wallet.currency)}
                </dd>
              </div>
              {wallet.cycle_started_at && (
                <div className='flex justify-between gap-3'>
                  <dt className='text-muted-foreground'>{t('Last top-up')}</dt>
                  <dd className='num font-medium'>
                    {formatDateTimeObject(new Date(wallet.cycle_started_at))}
                  </dd>
                </div>
              )}
              {overdraft && (
                <div className='flex justify-between gap-3'>
                  <dt className='text-muted-foreground'>
                    {t('Overdraft included')}
                  </dt>
                  <dd className='num font-medium'>
                    {formatBalance(wallet.overdraft, wallet.currency)}
                  </dd>
                </div>
              )}
            </dl>
            {wallet.steps.length > 0 && (
              <p className='text-muted-foreground text-xs'>
                {t('Warnings sent since the last top-up:')}{' '}
                {wallet.steps
                  .map(
                    (step) =>
                      `${step.threshold_percent}% · ${formatDateTimeObject(new Date(step.reached_at))}`
                  )
                  .join(', ')}
              </p>
            )}
          </>
        ) : (
          <p className='text-sm'>
            {t('Your requests are served once your first payment arrives.')}
          </p>
        )}
      </CardContent>
    </Card>
  )
}
