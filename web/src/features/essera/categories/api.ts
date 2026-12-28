import { queryOptions, useQuery } from '@tanstack/react-query'
import type { TFunction } from 'i18next'

import { api } from '@/lib/api'
import { translateServerText } from '@/lib/server-error-message'

import { useEsseraAccount } from '../account'

/** A hex colour, #rrggbb. */
export type CategoryColor = string

/** A group of the customer's API keys for their spend: a department, an AI agent, a project. */
export type SpendCategory = {
  id: string
  name: string
  color: CategoryColor
  archived: boolean
  /** The customer's active, unexpired keys in it. */
  keys: number
  created_at: string
}

/** One of the customer's active keys, as its admin sees them all. */
export type CustomerKey = {
  key_id: string
  name: string
  person_id: string
  person_email: string | null
  category_id: string | null
  created_at: string
  expires_at: string
}

export type CategorySpendRow = {
  ts: number
  /** null for the keys without a category */
  category_id: string | null
  requests: number
  tokens: number
  quota: number
}

export type CategoryAnswer<T> = {
  success: boolean
  message?: string
  data?: T
}

// A refusal (400, 403, 404, 409, 422) comes with a message for the person; a server failure is
// an error, and so is 401, so the session refresh still runs.
const answerRefusals = {
  validateStatus: (status: number) => status < 500 && status !== 401,
}

/** The Gateway's answer to a refused request, in the reader's language. */
export function categoryMessage(
  t: TFunction,
  answer: CategoryAnswer<unknown>
): string {
  if (!answer.message) return t('Data is temporarily unavailable')
  return translateServerText(t, answer.message)
}

function answered<T>(t: TFunction, answer: CategoryAnswer<T>): T {
  if (!answer.success || answer.data === undefined) {
    throw new Error(categoryMessage(t, answer))
  }
  return answer.data
}

export async function getCategories(
  t: TFunction
): Promise<{ categories: SpendCategory[] }> {
  const res = await api.get('/api/essera/categories', answerRefusals)
  return answered(t, res.data)
}

export async function addCategory(category: {
  name: string
  color: CategoryColor
}): Promise<CategoryAnswer<SpendCategory>> {
  const res = await api.post('/api/essera/categories', category, answerRefusals)
  return res.data
}

export async function changeCategory(
  id: string,
  change: { name?: string; color?: CategoryColor }
): Promise<CategoryAnswer<SpendCategory>> {
  const res = await api.patch(
    `/api/essera/categories/${encodeURIComponent(id)}`,
    change,
    answerRefusals
  )
  return res.data
}

export async function archiveCategory(
  id: string,
  action: 'archive' | 'restore'
): Promise<CategoryAnswer<SpendCategory>> {
  const res = await api.post(
    `/api/essera/categories/${encodeURIComponent(id)}/${action}`,
    undefined,
    answerRefusals
  )
  return res.data
}

export async function getCustomerKeys(t: TFunction): Promise<CustomerKey[]> {
  const res = await api.get('/api/essera/categories/keys', answerRefusals)
  return answered(t, res.data)
}

export async function assignKeyCategory(
  keyID: string,
  categoryID: string
): Promise<CategoryAnswer<{ key_id: string; category_id: string }>> {
  const res = await api.put(
    `/api/essera/categories/keys/${encodeURIComponent(keyID)}`,
    { category_id: categoryID },
    answerRefusals
  )
  return res.data
}

export async function getCategorySpend(
  t: TFunction,
  params: {
    start_timestamp: number
    end_timestamp: number
    default_time: string
  }
): Promise<{ bucket: string; rows: CategorySpendRow[]; truncated: boolean }> {
  const res = await api.get('/api/essera/categories/spend', {
    params,
    ...answerRefusals,
  })
  return answered(t, res.data)
}

export const CATEGORIES_QUERY_KEY = ['essera', 'categories'] as const

export function categoriesQueryOptions(t: TFunction) {
  return queryOptions({
    queryKey: CATEGORIES_QUERY_KEY,
    queryFn: () => getCategories(t),
    staleTime: 30_000,
    meta: { errorToast: false },
  })
}

/** The spend categories of the signed-in person's customer; none for operators. */
export function useSpendCategories(t: TFunction) {
  const account = useEsseraAccount()
  return useQuery({ ...categoriesQueryOptions(t), enabled: account !== null })
}

export function activeCategories(
  categories: SpendCategory[] | undefined
): SpendCategory[] {
  return (categories ?? []).filter((category) => !category.archived)
}
