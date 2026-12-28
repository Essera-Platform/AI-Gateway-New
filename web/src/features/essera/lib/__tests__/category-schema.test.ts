import type { TFunction } from 'i18next'
import { describe, expect, it } from 'vitest'

import { getCategorySchema, nameTaken } from '../category-schema'

const t = ((key: string) => key) as TFunction
const schema = getCategorySchema(t)

const categories = [
  { id: 'a', name: 'Support agent', archived: false },
  { id: 'b', name: 'Old project', archived: true },
]

describe('spend category form', () => {
  it('trims the name and keeps the colour as #rrggbb in lower case', () => {
    expect(schema.parse({ name: '  Sales ', color: ' #0D9488 ' })).toEqual({
      name: 'Sales',
      color: '#0d9488',
    })
  })

  it.each([
    ['an empty name', { name: '   ', color: '#dc2626' }],
    ['a name over 60 characters', { name: 'x'.repeat(61), color: '#dc2626' }],
    ['a colour name', { name: 'Sales', color: 'teal' }],
    ['a short hex colour', { name: 'Sales', color: '#0d948' }],
    ['a hex colour with alpha', { name: 'Sales', color: '#0d9488ff' }],
  ])('refuses %s', (_label, values) => {
    expect(schema.safeParse(values).success).toBe(false)
  })
})

describe('category name taken', () => {
  it('compares names of active categories without case', () => {
    expect(nameTaken(' support AGENT ', categories)).toBe(true)
  })

  it('lets an archived name be used again', () => {
    expect(nameTaken('Old project', categories)).toBe(false)
  })

  it('lets a category keep its own name', () => {
    expect(nameTaken('Support agent', categories, 'a')).toBe(false)
  })
})
