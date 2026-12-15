import type { TFunction } from 'i18next'
import { z } from 'zod'

import { CATEGORY_COLOR_PATTERN } from '../categories/constants'

export const CATEGORY_NAME_MAX = 60

export function getCategorySchema(t: TFunction) {
  return z.object({
    name: z
      .string()
      .trim()
      .min(1, t('Give the category a name.'))
      .max(
        CATEGORY_NAME_MAX,
        t('A category name has at most {{max}} characters.', {
          max: CATEGORY_NAME_MAX,
        })
      ),
    color: z
      .string()
      .trim()
      .regex(
        CATEGORY_COLOR_PATTERN,
        t('Pick a color, or enter one as #rrggbb.')
      )
      .transform((color) => color.toLowerCase()),
  })
}

export type CategoryValues = z.infer<ReturnType<typeof getCategorySchema>>

/** A name taken by another active category, as the Console compares them. */
export function nameTaken(
  name: string,
  categories: { id: string; name: string; archived: boolean }[],
  exceptID?: string
): boolean {
  const wanted = name.trim().toLocaleLowerCase()
  return categories.some(
    (category) =>
      !category.archived &&
      category.id !== exceptID &&
      category.name.toLocaleLowerCase() === wanted
  )
}
