import { zodResolver } from '@hookform/resolvers/zod'
import { useQueryClient } from '@tanstack/react-query'
import { Loader2 } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { HexColorPicker } from 'react-colorful'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { handleServerError } from '@/lib/handle-server-error'
import { cn } from '@/lib/utils'

import {
  CATEGORY_NAME_MAX,
  getCategorySchema,
  nameTaken,
  type CategoryValues,
} from '../lib/category-schema'
import {
  CATEGORIES_QUERY_KEY,
  addCategory,
  categoryMessage,
  changeCategory,
  type SpendCategory,
} from './api'
import {
  CATEGORY_COLOR_PATTERN,
  CATEGORY_NAME_EXAMPLE,
  CATEGORY_PRESETS,
  DEFAULT_CATEGORY_COLOR,
} from './constants'

type CategoryDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** The category to change; a new one when absent. */
  category?: SpendCategory
  categories: SpendCategory[]
}

/** Adds a spend category, or renames and recolours one, at the Console. */
export function CategoryDialog(props: CategoryDialogProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [isSubmitting, setIsSubmitting] = useState(false)
  const schema = useMemo(() => getCategorySchema(t), [t])
  const form = useForm<CategoryValues>({
    resolver: zodResolver(schema),
    defaultValues: { name: '', color: DEFAULT_CATEGORY_COLOR },
  })
  const editing = props.category

  useEffect(() => {
    if (!props.open) return
    form.reset({
      name: editing?.name ?? '',
      color: editing?.color ?? DEFAULT_CATEGORY_COLOR,
    })
  }, [props.open, editing, form])

  const onSubmit = async (values: CategoryValues) => {
    if (nameTaken(values.name, props.categories, editing?.id)) {
      form.setError('name', {
        message: t('A spend category with this name already exists.'),
      })
      return
    }
    setIsSubmitting(true)
    try {
      const result = editing
        ? await changeCategory(editing.id, values)
        : await addCategory(values)
      if (!result.success) {
        toast.error(categoryMessage(t, result))
        return
      }
      toast.success(editing ? t('Category saved') : t('Category created'))
      await queryClient.invalidateQueries({ queryKey: CATEGORIES_QUERY_KEY })
      props.onOpenChange(false)
    } catch (error) {
      handleServerError(error, t('Data is temporarily unavailable'))
    } finally {
      setIsSubmitting(false)
    }
  }

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={editing ? t('Edit Category') : t('Add Category')}
      description={t(
        'Every API key belongs to one spend category, so its spend is counted there.'
      )}
      contentClassName='sm:max-w-md'
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            onClick={() => props.onOpenChange(false)}
            disabled={isSubmitting}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' form='essera-category' disabled={isSubmitting}>
            {isSubmitting && <Loader2 className='animate-spin' />}
            {editing ? t('Save') : t('Create')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id='essera-category'
          onSubmit={form.handleSubmit(onSubmit)}
          className='grid gap-4'
        >
          <FormField
            control={form.control}
            name='name'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Name')}</FormLabel>
                <FormControl>
                  <Input
                    autoComplete='off'
                    maxLength={CATEGORY_NAME_MAX}
                    placeholder={t(CATEGORY_NAME_EXAMPLE)}
                    {...field}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={form.control}
            name='color'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Color')}</FormLabel>
                <ToggleGroup
                  value={[field.value.toLowerCase()]}
                  onValueChange={(values) => {
                    const next = values.find(
                      (value) => value !== field.value.toLowerCase()
                    )
                    if (next) field.onChange(next)
                  }}
                  aria-label={t('Color')}
                  variant='outline'
                  spacing={2}
                  className='grid w-full grid-cols-5 gap-2'
                >
                  {CATEGORY_PRESETS.map((preset) => (
                    <ToggleGroupItem
                      key={preset.color}
                      value={preset.color}
                      aria-label={t(preset.label)}
                      title={t(preset.label)}
                      className='w-full'
                    >
                      <span
                        aria-hidden='true'
                        className={cn(
                          'size-4 rounded-full',
                          field.value.toLowerCase() === preset.color &&
                            'ring-foreground ring-2 ring-offset-2'
                        )}
                        style={{ backgroundColor: preset.color }}
                      />
                    </ToggleGroupItem>
                  ))}
                </ToggleGroup>
                <HexColorPicker
                  aria-label={t('Custom color')}
                  color={
                    CATEGORY_COLOR_PATTERN.test(field.value)
                      ? field.value.toLowerCase()
                      : DEFAULT_CATEGORY_COLOR
                  }
                  onChange={field.onChange}
                  style={{ width: '100%', height: 168 }}
                />
                <div className='flex items-center gap-2'>
                  <span
                    aria-hidden='true'
                    className='border-input size-9 shrink-0 rounded-md border'
                    style={{
                      backgroundColor: CATEGORY_COLOR_PATTERN.test(field.value)
                        ? field.value
                        : undefined,
                    }}
                  />
                  <FormControl>
                    <Input
                      autoComplete='off'
                      spellCheck={false}
                      maxLength={7}
                      placeholder='#rrggbb'
                      aria-label={t('Hex color')}
                      className='font-mono'
                      {...field}
                    />
                  </FormControl>
                </div>
                <FormMessage />
              </FormItem>
            )}
          />
        </form>
      </Form>
    </Dialog>
  )
}
