import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Loader2, TriangleAlert } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { handleServerError } from '@/lib/handle-server-error'
import { formatDateTimeObject } from '@/lib/time'

import {
  CONFIRM_SIGN_IN,
  FUNDS_WEBHOOK_QUERY_KEY,
  billingMessage,
  fundsWebhookQueryOptions,
  removeFundsWebhook,
  renewFundsWebhookKey,
  setFundsWebhook,
  type BillingAnswer,
  type FundsWebhook,
  type FundsWebhookSet,
} from './api'
import { ConfirmIdentityDialog } from './confirm-identity-dialog'

type Change = 'set' | 'renew' | 'remove'

function SigningKeyDialog(props: {
  value: string | null
  onClose: () => void
}) {
  const { t } = useTranslation()
  return (
    <Dialog
      open={props.value !== null}
      onOpenChange={(open) => !open && props.onClose()}
      title={t('Webhook signing key')}
      description={t('Copy this key now. It will not be shown again.')}
      contentClassName='sm:max-w-lg'
      footer={
        <Button type='button' onClick={props.onClose}>
          {t('Done')}
        </Button>
      }
    >
      {props.value && (
        <div className='bg-muted/60 flex items-center gap-2 rounded-lg border py-1 ps-3 pe-1'>
          <code className='min-w-0 flex-1 font-mono text-[13px] break-all select-all'>
            {props.value}
          </code>
          <CopyButton value={props.value} aria-label={t('Copy signing key')} />
        </div>
      )}
    </Dialog>
  )
}

function LatestMessage(props: { latest: FundsWebhook['latest'] }) {
  const { t } = useTranslation()
  if (!props.latest) {
    return (
      <p className='text-muted-foreground text-xs'>{t('Nothing sent yet.')}</p>
    )
  }
  const { latest } = props
  return (
    <div className='flex flex-wrap items-center gap-2 text-xs'>
      <StatusBadge
        label={latest.delivered_at ? t('Delivered') : t('Not delivered')}
        variant={latest.delivered_at ? 'success' : 'danger'}
        copyable={false}
      />
      <span className='text-muted-foreground num'>
        {latest.threshold_percent}% ·{' '}
        {formatDateTimeObject(
          new Date(latest.delivered_at ?? latest.created_at)
        )}{' '}
        · {t('Attempts: {{count}}', { count: latest.attempts })}
      </span>
      {latest.failure && (
        <span className='text-destructive inline-flex items-center gap-1'>
          <TriangleAlert className='size-3.5' aria-hidden='true' />
          {latest.failure}
        </span>
      )}
    </div>
  )
}

/** Where the customer's own system is told that its funds run low, beside the emails. */
export function WebhookCard() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const { data, isLoading, error } = useQuery(fundsWebhookQueryOptions(t))
  const [editing, setEditing] = useState(false)
  const [address, setAddress] = useState('')
  const [asking, setAsking] = useState<'renew' | 'remove' | null>(null)
  const [unconfirmed, setUnconfirmed] = useState<Change | null>(null)
  const [signingKey, setSigningKey] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const change = async (what: Change) => {
    setBusy(true)
    try {
      const requests: Record<
        Change,
        () => Promise<BillingAnswer<FundsWebhookSet | { removed: true }>>
      > = {
        set: () => setFundsWebhook(address.trim()),
        renew: renewFundsWebhookKey,
        remove: removeFundsWebhook,
      }
      const answer = await requests[what]()
      if (answer.code === CONFIRM_SIGN_IN) {
        setAsking(null)
        setUnconfirmed(what)
        return
      }
      if (!answer.success) {
        toast.error(billingMessage(t, answer))
        return
      }
      setEditing(false)
      setAsking(null)
      const key =
        answer.data && 'signing_key' in answer.data && answer.data.signing_key
      if (key) setSigningKey(key)
      else {
        toast.success(
          what === 'remove' ? t('Webhook removed') : t('Webhook saved')
        )
      }
      await queryClient.invalidateQueries({ queryKey: FUNDS_WEBHOOK_QUERY_KEY })
    } catch (failure) {
      handleServerError(failure, t('Data is temporarily unavailable'))
    } finally {
      setBusy(false)
    }
  }

  const edit = () => {
    setAddress(data?.url ?? '')
    setEditing(true)
  }

  return (
    <section className='grid gap-3'>
      <h3 className='text-sm font-semibold'>{t('Low funds webhook')}</h3>
      <Card className='py-5'>
        <CardContent className='grid gap-3 px-5'>
          <p className='text-muted-foreground text-[13px]'>
            {t(
              'We send a signed message to your system at 80%, 90%, 95% and when your funds run out.'
            )}
          </p>
          {isLoading && <Loader2 className='size-4 animate-spin' />}
          {error && <p className='text-destructive text-sm'>{error.message}</p>}
          {data?.url && (
            <>
              <code className='bg-muted/60 rounded-lg border px-3 py-2 font-mono text-[13px] break-all'>
                {data.url}
              </code>
              <LatestMessage latest={data.latest} />
              <div className='flex flex-wrap gap-2'>
                <Button variant='outline' size='sm' onClick={edit}>
                  {t('Change address')}
                </Button>
                <Button
                  variant='outline'
                  size='sm'
                  onClick={() => setAsking('renew')}
                >
                  {t('New signing key')}
                </Button>
                <Button
                  variant='outline'
                  size='sm'
                  className='text-destructive'
                  onClick={() => setAsking('remove')}
                >
                  {t('Remove')}
                </Button>
              </div>
            </>
          )}
          {data && !data.url && (
            <Button
              variant='outline'
              size='sm'
              className='justify-self-start'
              onClick={edit}
            >
              {t('Add webhook')}
            </Button>
          )}
        </CardContent>
      </Card>

      <Dialog
        open={editing && unconfirmed === null}
        onOpenChange={setEditing}
        title={t('Low funds webhook')}
        description={t(
          'An https address of your system on the public internet.'
        )}
        contentClassName='sm:max-w-md'
        footer={
          <>
            <Button variant='outline' onClick={() => setEditing(false)}>
              {t('Cancel')}
            </Button>
            <Button
              type='submit'
              form='essera-funds-webhook'
              disabled={busy || !address.trim().startsWith('https://')}
            >
              {busy && <Loader2 className='animate-spin' />}
              {t('Save')}
            </Button>
          </>
        }
      >
        <form
          id='essera-funds-webhook'
          className='grid gap-2'
          onSubmit={(event) => {
            event.preventDefault()
            void change('set')
          }}
        >
          <Label htmlFor='essera-funds-webhook-url'>{t('Address')}</Label>
          <Input
            id='essera-funds-webhook-url'
            type='url'
            autoComplete='off'
            maxLength={500}
            placeholder='https://hooks.example.com/essera'
            value={address}
            onChange={(event) => setAddress(event.target.value)}
          />
        </form>
      </Dialog>
      <ConfirmDialog
        open={asking !== null}
        onOpenChange={(open) => !open && setAsking(null)}
        title={
          asking === 'remove' ? t('Remove the webhook?') : t('New signing key?')
        }
        desc={
          asking === 'remove'
            ? t('Your system is no longer told about your funds. Emails go on.')
            : t(
                'The current key stops working at once. Your system must use the new one.'
              )
        }
        confirmText={asking === 'remove' ? t('Remove') : t('Create')}
        destructive
        isLoading={busy}
        handleConfirm={() => asking && void change(asking)}
      />
      <ConfirmIdentityDialog
        open={unconfirmed !== null}
        onClose={() => setUnconfirmed(null)}
        onConfirmed={() => {
          const what = unconfirmed
          setUnconfirmed(null)
          if (what) void change(what)
        }}
      />
      <SigningKeyDialog
        value={signingKey}
        onClose={() => setSigningKey(null)}
      />
    </section>
  )
}
