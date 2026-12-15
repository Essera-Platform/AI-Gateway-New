import { useTranslation } from 'react-i18next'

import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'

import { useSpendCategories } from './api'

const ALL = '__all'
export const NO_CATEGORY = 'none'

type LogsCategoryFilterProps = {
  /** A category's id, NO_CATEGORY, or empty for every category. */
  value: string
  onChange: (value: string) => void
}

/** The usage logs' filter by spend category, archived ones included for their history. */
export function LogsCategoryFilter(props: LogsCategoryFilterProps) {
  const { t } = useTranslation()
  const { data } = useSpendCategories(t)
  const items = [
    { value: ALL, label: t('All categories') },
    { value: NO_CATEGORY, label: t('No category') },
    ...(data?.categories ?? []).map((category) => ({
      value: category.id,
      label: category.name,
    })),
  ]
  return (
    <Select
      items={items}
      value={props.value || ALL}
      onValueChange={(value) =>
        props.onChange(value === null || value === ALL ? '' : value)
      }
    >
      <SelectTrigger aria-label={t('Category')} className='w-full'>
        <SelectValue className='min-w-0 truncate' />
      </SelectTrigger>
      <SelectContent alignItemWithTrigger={false}>
        {items.map((item) => (
          <SelectItem key={item.value} value={item.value}>
            {item.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
