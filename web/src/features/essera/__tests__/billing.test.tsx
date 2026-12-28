import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import type { Billing } from '../billing/api'
import { BalanceCard } from '../billing/balance-card'
import { fundsState } from '../billing/funds-state'
import { TopUpCard } from '../billing/top-up-card'
import { WebhookCard } from '../billing/webhook-card'

vi.mock('../use-essera-managed', () => ({
  useEsseraManaged: () => ({ managed: true, signInMode: 'email_otp' }),
}))

const wallet: NonNullable<Billing['wallet']> = {
  currency: 'USD',
  balance: '20.500000',
  overdraft: '0.000000',
  available: '20.500000',
  cycle_total: '100.000000',
  cycle_started_at: '2026-12-04T15:05:00Z',
  used_percent: 79,
  used_up: false,
  steps: [],
}

const billing: Billing = {
  arrangement: 'prepaid',
  wallet,
  payment_reference: 'ESS-7KQ4MZ',
  payment_instructions: '',
  warned_email: 'owner@acme.example',
  webhooks_available: true,
}

const withWallet = (change: Partial<typeof wallet>) => ({
  ...billing,
  wallet: { ...wallet, ...change },
})

const answer = (data: unknown) => ({
  status: 200,
  data: { success: true, data },
})

function renderWebhook(url: string | null) {
  vi.spyOn(api, 'get').mockResolvedValue(
    answer({ url, updated_at: null, latest: null })
  )
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <WebhookCard />
    </QueryClientProvider>
  )
}

beforeEach(() => {
  // input-otp measures its slots, which jsdom does not lay out.
  document.elementFromPoint ??= () => null
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('funds state', () => {
  it('follows the warning steps of the Console', () => {
    expect(fundsState(undefined)).toBe('none')
    expect(fundsState({ ...billing, arrangement: 'partner' })).toBe('none')
    expect(fundsState({ ...billing, wallet: null })).toBe('awaiting')
    expect(fundsState(billing)).toBe('healthy')
    expect(fundsState(withWallet({ used_percent: 80 }))).toBe('low')
    expect(fundsState(withWallet({ used_percent: 99, used_up: true }))).toBe(
      'out'
    )
  })
})

describe('the funds on the Billing page', () => {
  it('shows what is left, how much is used and the warnings sent', () => {
    render(
      <BalanceCard
        billing={withWallet({
          used_percent: 83,
          steps: [
            { threshold_percent: 80, reached_at: '2026-12-27T08:12:00Z' },
          ],
        })}
      />
    )
    expect(screen.getByRole('progressbar')).toHaveAttribute(
      'aria-valuenow',
      '83'
    )
    expect(screen.getByText('Running low')).toBeInTheDocument()
    expect(screen.getByText(/80% · /)).toBeInTheDocument()
    expect(screen.queryByText('Overdraft included')).not.toBeInTheDocument()
  })

  it('names the reference to pay with, and no payment link or card field', () => {
    const { container } = render(<TopUpCard billing={billing} />)
    expect(screen.getByText('ESS-7KQ4MZ')).toBeInTheDocument()
    expect(container.querySelector('a, input, iframe')).toBeNull()
  })
})

describe('the low funds webhook', () => {
  it('shows the signing key of a new webhook once', async () => {
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue(
        answer({ url: 'https://hooks.acme.example/', signing_key: 'whsec_1' })
      )
    renderWebhook(null)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Add webhook' }))
    const address = await screen.findByLabelText('Address')
    await user.type(address, 'http://hooks.acme.example/')
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
    await user.clear(address)
    await user.type(address, 'https://hooks.acme.example/')
    await user.click(screen.getByRole('button', { name: 'Save' }))

    expect(await screen.findByText('whsec_1')).toBeInTheDocument()
    expect(put).toHaveBeenCalledWith(
      '/api/essera/billing/webhook',
      { url: 'https://hooks.acme.example/' },
      expect.anything()
    )
    await user.click(screen.getByRole('button', { name: 'Done' }))
    await waitFor(() =>
      expect(screen.queryByText('whsec_1')).not.toBeInTheDocument()
    )
  })

  it('makes the change after the admin confirms who they are', async () => {
    const remove = vi
      .spyOn(api, 'delete')
      .mockResolvedValueOnce({
        status: 403,
        data: {
          success: false,
          code: 'ESSERA_CONFIRM_SIGN_IN',
          message: 'Confirm it is you to change billing settings.',
        },
      })
      .mockResolvedValueOnce(answer({ removed: true }))
    const post = vi
      .spyOn(api, 'post')
      .mockResolvedValueOnce(answer({ next: 'code', expires_in: 180 }))
      .mockResolvedValueOnce(answer({ confirmed: true }))
    renderWebhook('https://hooks.acme.example/')
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Remove' }))
    const dialog = await screen.findByRole('alertdialog')
    await user.click(within(dialog).getByRole('button', { name: 'Remove' }))
    expect(await screen.findByText('Confirm it is you')).toBeInTheDocument()
    await user.type(await screen.findByRole('textbox'), '12345678')

    await waitFor(() => expect(remove).toHaveBeenCalledTimes(2))
    expect(post.mock.calls.map((call) => call[0])).toEqual([
      '/api/essera/confirm',
      '/api/essera/confirm/continue',
    ])
    expect(post.mock.calls[1][1]).toEqual({ code: '12345678' })
  })
})
