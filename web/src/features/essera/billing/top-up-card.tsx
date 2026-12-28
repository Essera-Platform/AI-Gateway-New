import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Card, CardContent } from '@/components/ui/card'

import type { Billing } from './api'

/** How the customer pays in: a transfer that carries its payment reference. */
export function TopUpCard(props: { billing: Billing }) {
  const { t } = useTranslation()
  const { payment_reference: reference, payment_instructions: instructions } =
    props.billing
  return (
    <Card className='py-5'>
      <CardContent className='grid content-start gap-4 px-5'>
        <span className='text-muted-foreground text-xs font-semibold'>
          {t('How to top up')}
        </span>
        <p className='text-sm whitespace-pre-line'>
          {instructions ||
            t('Contact your Essera account manager for payment details.')}
        </p>
        {reference && (
          <div className='grid gap-1.5'>
            <div className='bg-muted/60 flex items-center justify-between gap-2 rounded-lg border py-1 ps-3 pe-1'>
              <code className='font-mono text-sm font-semibold'>
                {reference}
              </code>
              <CopyButton
                value={reference}
                variant='ghost'
                aria-label={t('Copy payment reference')}
              />
            </div>
            <p className='text-muted-foreground text-xs'>
              {t(
                'Put this reference on your transfer, so the payment reaches your account.'
              )}
            </p>
          </div>
        )}
        {props.billing.warned_email && (
          <p className='text-muted-foreground text-xs'>
            {t('Emails about your funds go to {{email}}.', {
              email: props.billing.warned_email,
            })}
          </p>
        )}
      </CardContent>
    </Card>
  )
}
