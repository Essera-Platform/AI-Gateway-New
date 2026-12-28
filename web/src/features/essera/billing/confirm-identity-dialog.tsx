import { Loader2 } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { PasswordInput } from '@/components/password-input'
import { Button } from '@/components/ui/button'
import { handleServerError } from '@/lib/handle-server-error'

import { SignInCodeStep } from '../components/sign-in-code-step'
import { useEsseraManaged } from '../use-essera-managed'
import {
  billingMessage,
  continueConfirm,
  startConfirm,
  type ConfirmAnswer,
} from './api'

const CODE_EXPIRED = 'The code has expired. Send a new code.'
const DEFAULT_CODE_SECONDS = 180

type ConfirmIdentityDialogProps = {
  open: boolean
  onClose: () => void
  onConfirmed: () => void
}

/**
 * Asks the signed-in admin to prove themselves again before a billing change: with a code sent
 * to their own email, or their password where the gateway signs in with one.
 */
export function ConfirmIdentityDialog(props: ConfirmIdentityDialogProps) {
  const { t } = useTranslation()
  const { signInMode } = useEsseraManaged()
  const byPassword = signInMode === 'password'

  return (
    <Dialog
      open={props.open}
      onOpenChange={(open) => !open && props.onClose()}
      title={t('Confirm it is you')}
      description={
        byPassword
          ? t('Enter your password to change billing settings.')
          : t(
              'We sent a code to your email. Enter it to change billing settings.'
            )
      }
      contentClassName='sm:max-w-md'
    >
      <ConfirmIdentityForm
        byPassword={byPassword}
        onConfirmed={props.onConfirmed}
      />
    </Dialog>
  )
}

type ConfirmIdentityFormProps = {
  byPassword: boolean
  onConfirmed: () => void
}

/** Lives only while the dialog is open, so each opening sends one code and keeps nothing. */
function ConfirmIdentityForm(props: ConfirmIdentityFormProps) {
  const { t } = useTranslation()
  const [busy, setBusy] = useState(!props.byPassword)
  const [password, setPassword] = useState('')
  const [code, setCode] = useState<{
    round: number
    expiresIn: number
    expired: boolean
  } | null>(null)

  const submit = async (request: () => Promise<ConfirmAnswer>) => {
    setBusy(true)
    try {
      const answer = await request()
      if (answer.success && answer.data?.confirmed) {
        props.onConfirmed()
        return
      }
      if (answer.success && answer.data?.next === 'code') {
        const expiresIn = answer.data.expires_in || DEFAULT_CODE_SECONDS
        setCode((current) => ({
          round: (current?.round ?? 0) + 1,
          expiresIn,
          expired: false,
        }))
        return
      }
      if (answer.message !== CODE_EXPIRED) {
        toast.error(billingMessage(t, answer))
      }
      // The step is spent by any answer: the person asks for another code.
      setCode((current) => current && { ...current, expired: true })
    } catch (error) {
      handleServerError(error, t('Data is temporarily unavailable'))
    } finally {
      setBusy(false)
    }
  }

  const asked = useRef(false)
  useEffect(() => {
    if (props.byPassword || asked.current) return
    asked.current = true
    void submit(() => startConfirm())
    // eslint-disable-next-line react-hooks/exhaustive-deps -- one code each time it opens
  }, [props.byPassword])

  return (
    <>
      {props.byPassword && (
        <form
          className='grid gap-4'
          onSubmit={(event) => {
            event.preventDefault()
            void submit(() => startConfirm(password))
          }}
        >
          <PasswordInput
            aria-label={t('Password')}
            autoComplete='current-password'
            value={password}
            onChange={(event) => setPassword(event.target.value)}
          />
          <Button type='submit' disabled={busy || password === ''}>
            {busy && <Loader2 className='animate-spin' />}
            {t('Confirm')}
          </Button>
        </form>
      )}
      {!props.byPassword && code && (
        <SignInCodeStep
          key={code.round}
          expiresIn={code.expiresIn}
          expiredByServer={code.expired}
          canResend
          isLoading={busy}
          submitLabel={t('Confirm')}
          onSubmit={(values) => submit(() => continueConfirm(values.code))}
          onResend={() => void submit(() => startConfirm())}
        />
      )}
      {!props.byPassword && !code && (
        <div className='flex justify-center py-6'>
          {busy ? (
            <Loader2
              className='text-muted-foreground size-5 animate-spin'
              aria-label={t('Loading...')}
            />
          ) : (
            <Button
              variant='outline'
              onClick={() => void submit(() => startConfirm())}
            >
              {t('Send a new code')}
            </Button>
          )}
        </div>
      )}
    </>
  )
}
