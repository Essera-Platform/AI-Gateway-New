import { Plus } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { StaticDataTable } from '@/components/data-table'
import { SectionPageLayout } from '@/components/layout'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'

import { activeCategories, useSpendCategories, type SpendCategory } from './api'
import { CategoryBadge } from './category-badge'
import { CategoryDialog } from './category-dialog'
import { CategoryRowActions } from './category-row-actions'
import { KeysWithoutCategory } from './keys-without-category'

/**
 * The customer's spend categories, for its admin: every new API key is made in one, and the
 * dashboard shows the spend by category. Kept by the Console.
 */
export function EsseraSpendCategories() {
  const { t } = useTranslation()
  const [dialog, setDialog] = useState<{
    open: boolean
    category?: SpendCategory
  }>({ open: false })
  const { data, isLoading, error } = useSpendCategories(t)
  const categories = data?.categories ?? []

  let empty = t(
    'No spend categories yet. Add one, and every new API key is made in a category.'
  )
  if (isLoading) empty = t('Loading...')
  if (error) empty = error.message

  return (
    <>
      <SectionPageLayout>
        <SectionPageLayout.Title>
          {t('Spend Categories')}
        </SectionPageLayout.Title>
        <SectionPageLayout.Actions>
          <Button
            className='h-9 px-4'
            onClick={() => setDialog({ open: true })}
          >
            <Plus className='h-4 w-4' />
            {t('Add Category')}
          </Button>
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          <div className='space-y-6'>
            <StaticDataTable
              data={categories}
              getRowKey={(category) => category.id}
              empty={categories.length === 0}
              emptyContent={
                <span className='text-muted-foreground text-sm'>{empty}</span>
              }
              columns={[
                {
                  id: 'name',
                  header: t('Category'),
                  cell: (category) => <CategoryBadge category={category} />,
                },
                {
                  id: 'keys',
                  header: t('API Keys'),
                  className: 'w-28',
                  cell: (category) => (
                    <span className='num font-mono'>{category.keys}</span>
                  ),
                },
                {
                  id: 'status',
                  header: t('Status'),
                  className: 'w-36',
                  cell: (category) => (
                    <StatusBadge
                      label={category.archived ? t('Archived') : t('Active')}
                      variant={category.archived ? 'neutral' : 'success'}
                      copyable={false}
                    />
                  ),
                },
                {
                  id: 'actions',
                  header: t('Actions'),
                  className: 'w-20',
                  cell: (category) => (
                    <CategoryRowActions
                      category={category}
                      onEdit={(edited) =>
                        setDialog({ open: true, category: edited })
                      }
                    />
                  ),
                },
              ]}
            />
            <KeysWithoutCategory active={activeCategories(categories)} />
          </div>
        </SectionPageLayout.Content>
      </SectionPageLayout>
      <CategoryDialog
        open={dialog.open}
        onOpenChange={(open) => setDialog((current) => ({ ...current, open }))}
        category={dialog.category}
        categories={categories}
      />
    </>
  )
}
