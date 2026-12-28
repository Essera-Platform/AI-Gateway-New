import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import type { SpendCategory } from '../categories/api'
import { KeysWithoutCategory } from '../categories/keys-without-category'

const support: SpendCategory = {
  id: 'cat-1',
  name: 'Support agent',
  color: '#0d9488',
  archived: false,
  keys: 0,
  created_at: '2026-12-15T10:00:00Z',
}

const keys = [
  {
    key_id: 'k_old',
    name: 'Before categories',
    person_id: 'p1',
    person_email: 'user-1@acme.example',
    category_id: null,
    created_at: '2026-12-01T10:00:00Z',
    expires_at: '2027-03-01T10:00:00Z',
  },
  {
    key_id: 'k_new',
    name: 'Already in one',
    person_id: 'p1',
    person_email: 'user-1@acme.example',
    category_id: 'cat-1',
    created_at: '2026-12-15T10:00:00Z',
    expires_at: '2027-03-15T10:00:00Z',
  },
]

function renderSection(active: SpendCategory[]) {
  vi.spyOn(api, 'get').mockResolvedValue({
    status: 200,
    data: { success: true, data: keys },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <KeysWithoutCategory active={active} />
    </QueryClientProvider>
  )
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('keys without a category', () => {
  it('lists only the keys that have no category', async () => {
    renderSection([support])

    expect(await screen.findByText('Before categories')).toBeInTheDocument()
    expect(screen.queryByText('Already in one')).not.toBeInTheDocument()
  })

  it('assigns the chosen category once the admin confirms', async () => {
    const put = vi.spyOn(api, 'put').mockResolvedValue({
      status: 200,
      data: { success: true, data: { key_id: 'k_old', category_id: 'cat-1' } },
    })
    renderSection([support])
    const user = userEvent.setup()

    await user.click(
      await screen.findByRole('combobox', { name: /Before categories/ })
    )
    await user.click(
      await screen.findByRole('option', { name: 'Support agent' })
    )
    expect(put).not.toHaveBeenCalled()
    await user.click(await screen.findByRole('button', { name: 'Assign' }))

    await waitFor(() =>
      expect(put).toHaveBeenCalledWith(
        '/api/essera/categories/keys/k_old',
        { category_id: 'cat-1' },
        expect.anything()
      )
    )
  })

  it('shows nothing while the customer has no active category', async () => {
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <KeysWithoutCategory active={[]} />
      </QueryClientProvider>
    )

    expect(container).toBeEmptyDOMElement()
  })
})
