import { useQueryClient } from '@tanstack/react-query'
import { Archive, ArchiveRestore, Pencil } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { DataTableRowActionMenu } from '@/components/data-table/core/row-action-menu'
import {
  DropdownMenuItem,
  DropdownMenuShortcut,
} from '@/components/ui/dropdown-menu'
import { handleServerError } from '@/lib/handle-server-error'

import {
  CATEGORIES_QUERY_KEY,
  archiveCategory,
  categoryMessage,
  type SpendCategory,
} from './api'

type CategoryRowActionsProps = {
  category: SpendCategory
  onEdit: (category: SpendCategory) => void
}

/** Edit a category, and archive it (kept for history, chosen for no new key) or restore it. */
export function CategoryRowActions(props: CategoryRowActionsProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [busy, setBusy] = useState(false)
  const action = props.category.archived ? 'restore' : 'archive'

  const run = async () => {
    setBusy(true)
    try {
      const result = await archiveCategory(props.category.id, action)
      if (!result.success) {
        toast.error(categoryMessage(t, result))
        return
      }
      toast.success(
        action === 'archive' ? t('Category archived') : t('Category restored')
      )
      await queryClient.invalidateQueries({ queryKey: CATEGORIES_QUERY_KEY })
    } catch (error) {
      handleServerError(error, t('Data is temporarily unavailable'))
    } finally {
      setBusy(false)
    }
  }

  return (
    <DataTableRowActionMenu ariaLabel={t('Open menu')} contentClassName='w-48'>
      <DropdownMenuItem
        disabled={busy}
        onClick={() => props.onEdit(props.category)}
      >
        {t('Edit')}
        <DropdownMenuShortcut>
          <Pencil size={16} />
        </DropdownMenuShortcut>
      </DropdownMenuItem>
      <DropdownMenuItem disabled={busy} onClick={run}>
        {action === 'archive' ? t('Archive') : t('Restore')}
        <DropdownMenuShortcut>
          {action === 'archive' ? (
            <Archive size={16} />
          ) : (
            <ArchiveRestore size={16} />
          )}
        </DropdownMenuShortcut>
      </DropdownMenuItem>
    </DataTableRowActionMenu>
  )
}
