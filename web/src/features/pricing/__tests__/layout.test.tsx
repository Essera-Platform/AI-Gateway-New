// Added by Essera, 2026-12: the Model Square keeps the public top navigation for everyone.
import type { ReactNode } from 'react'
import { render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { useAuthStore } from '@/stores/auth-store'

import { Pricing } from '../index'

vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useSearch: () => ({}),
}))
vi.mock('@/components/layout', () => ({
  PublicLayout: (props: { children: ReactNode }) => (
    <div data-testid='public-shell'>{props.children}</div>
  ),
  AuthenticatedLayout: (props: { children: ReactNode }) => (
    <div data-testid='console-shell'>{props.children}</div>
  ),
}))
vi.mock('@/features/essera/use-essera-managed', () => ({
  useEsseraManaged: () => ({ managed: true, signInMode: 'email_otp' }),
}))
vi.mock('../hooks/use-pricing-data', () => ({
  usePricingData: () => ({ isLoading: true, models: [] }),
}))

describe('Model Square layout on a managed gateway', () => {
  afterEach(() => {
    useAuthStore.setState((state) => ({
      auth: { ...state.auth, user: null },
    }))
  })

  it('keeps the public top navigation and no console sidebar for someone signed in', () => {
    useAuthStore.setState((state) => ({
      auth: { ...state.auth, user: { id: 3, username: 'person', role: 1 } as never },
    }))

    render(<Pricing />)

    expect(screen.getByTestId('public-shell')).toBeInTheDocument()
    expect(screen.queryByTestId('console-shell')).not.toBeInTheDocument()
  })
})
