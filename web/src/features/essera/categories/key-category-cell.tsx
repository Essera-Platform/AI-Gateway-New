import { useTranslation } from 'react-i18next'

import { useSpendCategories } from './api'
import { CategoryBadge } from './category-badge'

/** A key's spend category in the keys table, by its id. */
export function KeyCategoryCell(props: { categoryId?: string | null }) {
  const { t } = useTranslation()
  const { data } = useSpendCategories(t)
  const category = data?.categories.find((c) => c.id === props.categoryId)
  if (props.categoryId && !category) {
    return <span className='text-muted-foreground text-xs'>—</span>
  }
  return <CategoryBadge category={category ?? null} />
}
