import { Loader2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'

import { useBilling, type Billing } from './api'
import { BalanceCard } from './balance-card'
import { BillingHistory } from './history'
import { TopUpCard } from './top-up-card'
import { WebhookCard } from './webhook-card'

function BillingContent(props: { billing: Billing }) {
  const { t } = useTranslation()
  if (props.billing.arrangement === 'partner') {
    return (
      <p className='text-muted-foreground text-sm'>
        {t('Your partner pays for your usage. Ask them about billing.')}
      </p>
    )
  }
  return (
    <div className='grid gap-6 p-px'>
      <div className='grid gap-4 lg:grid-cols-2'>
        {props.billing.arrangement === 'prepaid' && (
          <BalanceCard billing={props.billing} />
        )}
        <TopUpCard billing={props.billing} />
      </div>
      <BillingHistory />
      {props.billing.webhooks_available && <WebhookCard />}
    </div>
  )
}

/**
 * The customer's funds for its admin: what is left, how to top up, what was paid in and where
 * its system is told. Kept by the Console; no payment details are entered here.
 */
export function EsseraBilling() {
  const { t } = useTranslation()
  const { data, error } = useBilling(t)
  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>{t('Billing')}</SectionPageLayout.Title>
      <SectionPageLayout.Content>
        {data && <BillingContent billing={data} />}
        {!data && error && (
          <p role='alert' className='text-muted-foreground text-sm'>
            {error.message}
          </p>
        )}
        {!data && !error && (
          <Loader2
            className='text-muted-foreground size-5 animate-spin'
            aria-label={t('Loading...')}
          />
        )}
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
