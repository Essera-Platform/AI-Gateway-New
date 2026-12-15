import { useQuery } from '@tanstack/react-query'
import { VChart } from '@visactor/react-vchart'
import { Tags } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { IconBadge } from '@/components/ui/icon-badge'
import { useTheme } from '@/context/theme-provider'
import { DEFAULT_TIME_GRANULARITY } from '@/features/dashboard/constants'
import {
  buildQueryParams,
  getDefaultDays,
  processChartData,
} from '@/features/dashboard/lib'
import type {
  DashboardFilters,
  QuotaDataItem,
} from '@/features/dashboard/types'
import { esseraChartTheme } from '@/features/essera/brand/chart-theme'
import { computeTimeRange } from '@/lib/time'
import { VCHART_OPTION } from '@/lib/vchart'

import { getCategorySpend, useSpendCategories } from './api'

const UNCATEGORIZED_FILL = '#a1a1aa'
const OTHER_FILL = '#d4d4d8'

type SpendByCategoryChartProps = {
  filters: DashboardFilters
}

/**
 * The dashboard's spend by category over the chosen window, each category in its colour: the
 * customer's for an admin, the person's own keys for a user.
 */
export function SpendByCategoryChart(props: SpendByCategoryChartProps) {
  const { t } = useTranslation()
  const { resolvedTheme } = useTheme()
  const [themeReady, setThemeReady] = useState(false)
  const categoriesQuery = useSpendCategories(t)
  const categories = categoriesQuery.data?.categories
  const granularity = props.filters.time_granularity ?? DEFAULT_TIME_GRANULARITY
  const params = useMemo(
    () =>
      buildQueryParams(
        computeTimeRange(
          getDefaultDays(props.filters.time_granularity),
          props.filters.start_timestamp,
          props.filters.end_timestamp
        ),
        props.filters
      ),
    [props.filters]
  )
  const spendQuery = useQuery({
    queryKey: ['essera', 'categories', 'spend', params],
    queryFn: () => getCategorySpend(t, params),
    enabled: (categories?.length ?? 0) > 0,
    meta: { errorToast: false },
  })

  useEffect(() => {
    void import('@visactor/vchart').then((m) => {
      m.ThemeManager.setCurrentTheme(
        resolvedTheme === 'dark' ? 'dark' : 'light'
      )
      setThemeReady(true)
    })
  }, [resolvedTheme])

  const noCategory = t('No category')
  const chart = useMemo(() => {
    const names = new Map(categories?.map((c) => [c.id, c]) ?? [])
    const items: QuotaDataItem[] = (spendQuery.data?.rows ?? []).map((row) => ({
      created_at: row.ts,
      model_name: row.category_id
        ? (names.get(row.category_id)?.name ?? noCategory)
        : noCategory,
      quota: row.quota,
      count: row.requests,
      token_used: row.tokens,
    }))
    // Each category keeps its place in every bar: the biggest spender at the bottom.
    const totals = new Map<string, number>()
    for (const item of items) {
      const name = item.model_name ?? ''
      totals.set(name, (totals.get(name) ?? 0) + (item.quota ?? 0))
    }
    const rank = (name = '') =>
      name === noCategory ? -1 : (totals.get(name) ?? 0)
    const processed = processChartData(items, granularity, t)
    const bars = processed.spec_line?.data?.[0]?.values as
      | { Time: string; Model: string }[]
      | undefined
    if (bars) {
      const times = new Map<string, number>()
      for (const bar of bars) {
        if (!times.has(bar.Time)) times.set(bar.Time, times.size)
      }
      bars.sort(
        (a, b) =>
          (times.get(a.Time) ?? 0) - (times.get(b.Time) ?? 0) ||
          rank(b.Model) - rank(a.Model)
      )
    }
    const domain = [...totals.keys()].sort((a, b) => rank(b) - rank(a))
    const otherLabel = t('Other')
    const range = domain.map((name) => {
      const category = categories?.find((c) => c.name === name)
      return category?.color ?? UNCATEGORIZED_FILL
    })
    const color = {
      type: 'ordinal',
      domain: [...domain, otherLabel],
      range: [...range, OTHER_FILL],
    }
    return {
      spec: processed.spec_line && { ...processed.spec_line, color },
      total: processed.totalQuotaDisplay,
      empty: items.length === 0,
    }
  }, [spendQuery.data, categories, granularity, noCategory, t])

  if (!categories || categories.length === 0) return null

  return (
    <div className='bg-card shadow-card overflow-hidden rounded-xl border'>
      <div className='flex items-center gap-2 px-3 py-2 sm:px-5 sm:pt-4 sm:pb-2'>
        <IconBadge tone='success' size='sm'>
          <Tags />
        </IconBadge>
        <div className='text-base font-bold tracking-tight'>
          {t('Spend by category')}
        </div>
        <span className='text-muted-foreground num text-xs'>
          {t('Total:')} {chart.total}
        </span>
      </div>
      <div className='h-[300px] p-1.5 sm:h-96 sm:px-4 sm:pb-3'>
        {spendQuery.error && (
          <p className='text-muted-foreground p-4 text-sm'>
            {spendQuery.error.message}
          </p>
        )}
        {!spendQuery.error && chart.empty && !spendQuery.isLoading && (
          <p className='text-muted-foreground p-4 text-sm'>
            {t('No spend in this period.')}
          </p>
        )}
        {themeReady && chart.spec && !chart.empty && (
          <VChart
            key={`${resolvedTheme}-${granularity}-${spendQuery.dataUpdatedAt}`}
            spec={{
              ...chart.spec,
              theme: esseraChartTheme(
                resolvedTheme === 'dark' ? 'dark' : 'light'
              ),
              background: 'transparent',
            }}
            option={VCHART_OPTION}
          />
        )}
      </div>
    </div>
  )
}
