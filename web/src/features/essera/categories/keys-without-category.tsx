import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { StaticDataTable } from '@/components/data-table'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { TitledCard } from '@/components/ui/titled-card'
import { handleServerError } from '@/lib/handle-server-error'

import {
  CATEGORIES_QUERY_KEY,
  assignKeyCategory,
  categoryMessage,
  getCustomerKeys,
  type CustomerKey,
  type SpendCategory,
} from './api'

const CUSTOMER_KEYS_QUERY_KEY = ['essera', 'categories', 'keys'] as const

type KeysWithoutCategoryProps = {
  active: SpendCategory[]
}

/**
 * The customer's keys made before its categories: the admin gives each one its category, once.
 * Their earlier spend counts toward it too.
 */
export function KeysWithoutCategory(props: KeysWithoutCategoryProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [assigning, setAssigning] = useState<{
    key: CustomerKey
    category: SpendCategory
  } | null>(null)
  const [busy, setBusy] = useState(false)
  const { data, error } = useQuery({
    queryKey: CUSTOMER_KEYS_QUERY_KEY,
    queryFn: () => getCustomerKeys(t),
    meta: { errorToast: false },
  })
  const keys = (data ?? []).filter((key) => key.category_id === null)

  if (error) {
    return <p className='text-muted-foreground text-sm'>{error.message}</p>
  }
  if (keys.length === 0 || props.active.length === 0) return null

  const assign = async () => {
    if (!assigning) return
    setBusy(true)
    try {
      const result = await assignKeyCategory(
        assigning.key.key_id,
        assigning.category.id
      )
      if (!result.success) {
        toast.error(categoryMessage(t, result))
        return
      }
      toast.success(t('Category assigned'))
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: CUSTOMER_KEYS_QUERY_KEY }),
        queryClient.invalidateQueries({ queryKey: CATEGORIES_QUERY_KEY }),
      ])
    } catch (failure) {
      handleServerError(failure, t('Data is temporarily unavailable'))
    } finally {
      setBusy(false)
      setAssigning(null)
    }
  }

  return (
    <TitledCard
      title={t('Keys without a category')}
      description={t(
        'These keys were made before the categories. Give each one its category; it cannot be changed afterwards.'
      )}
    >
      <StaticDataTable
        data={keys}
        getRowKey={(key) => key.key_id}
        columns={[
          {
            id: 'name',
            header: t('Name'),
            cell: (key) => (
              <div className='flex min-w-0 flex-col'>
                <span className='truncate font-medium'>{key.name}</span>
                <span className='text-muted-foreground truncate font-mono text-xs'>
                  {key.key_id}
                </span>
              </div>
            ),
          },
          {
            id: 'person',
            header: t('User'),
            cell: (key) => (
              <span className='text-muted-foreground'>
                {key.person_email ?? '—'}
              </span>
            ),
          },
          {
            id: 'category',
            header: t('Category'),
            className: 'w-56',
            cell: (key) => (
              <Select
                value={null}
                onValueChange={(id) => {
                  const category = props.active.find((c) => c.id === id)
                  if (category) setAssigning({ key, category })
                }}
              >
                <SelectTrigger
                  className='w-full'
                  aria-label={t('Assign a category to {{name}}', {
                    name: key.name,
                  })}
                >
                  <SelectValue placeholder={t('Assign a category')} />
                </SelectTrigger>
                <SelectContent alignItemWithTrigger={false}>
                  {props.active.map((category) => (
                    <SelectItem key={category.id} value={category.id}>
                      {category.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            ),
          },
        ]}
      />
      <ConfirmDialog
        open={assigning !== null}
        onOpenChange={(open) => !open && setAssigning(null)}
        title={t('Assign the category?')}
        desc={t(
          'The key {{key}} goes to {{category}}, with all its spend. A key keeps its category; this cannot be changed later.',
          {
            key: assigning?.key.name ?? '',
            category: assigning?.category.name ?? '',
          }
        )}
        confirmText={t('Assign')}
        isLoading={busy}
        handleConfirm={assign}
      />
    </TitledCard>
  )
}
