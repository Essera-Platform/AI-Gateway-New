import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'
import { cn } from '@/lib/utils'

import type { SpendCategory } from './api'

type CategoryBadgeProps = {
  category: Pick<SpendCategory, 'name' | 'color' | 'archived'> | null
  className?: string
}

/** A key's spend category; a key without one says so. */
export function CategoryBadge(props: CategoryBadgeProps) {
  const { t } = useTranslation()
  if (!props.category) {
    return (
      <span className={cn('text-muted-foreground text-xs', props.className)}>
        {t('No category')}
      </span>
    )
  }
  return (
    <StatusBadge
      label={props.category.name}
      copyable={false}
      style={{ color: props.category.color }}
      className={cn(props.category.archived && 'opacity-60', props.className)}
    >
      <span
        aria-hidden='true'
        className='size-1.5 shrink-0 rounded-full bg-current'
      />
      <span className='text-foreground min-w-0 truncate leading-normal'>
        {props.category.name}
      </span>
    </StatusBadge>
  )
}
