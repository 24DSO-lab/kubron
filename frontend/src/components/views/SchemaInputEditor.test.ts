// @vitest-environment happy-dom
// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

vi.mock('vue-i18n', async importOriginal => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return { ...actual, useI18n: () => ({ t: (key: string, values?: Record<string, unknown>) => values?.field ? `${key}: ${values.field}` : key }) }
})

import SchemaInputEditor from './SchemaInputEditor.vue'

describe('SchemaInputEditor', () => {
  it('renders typed required fields and allows optional properties and array items', async () => {
    const wrapper = mount(SchemaInputEditor, {
      props: {
        label: 'incident.open',
        schema: {
          version: 1, type: 'object', required: ['kind', 'name'],
          properties: {
            kind: { version: 1, type: 'string', enum: ['Pod', 'Deployment'] },
            name: { version: 1, type: 'string', minLength: 1, maxLength: 253 },
            replicas: { version: 1, type: 'integer', minimum: 1, maximum: 10 },
            labels: { version: 1, type: 'array', items: { version: 1, type: 'string' }, maxItems: 3 },
          },
        },
        modelValue: { kind: 'Pod', name: 'api', labels: ['app'] },
      },
    })
    expect(wrapper.text()).toContain('incident.open')
    expect((wrapper.find('select').element as HTMLSelectElement).value).toBe('Pod')
    expect(wrapper.findAll('input[type="text"]')).toHaveLength(1)
    expect(wrapper.findAll('input[type="checkbox"]')).toHaveLength(2)
    const emitted = wrapper.emitted('update:modelValue') ?? []
    await wrapper.findAll('button').find(button => button.text() === 'autonomous.plans.addItem')!.trigger('click')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({ kind: 'Pod', name: 'api', labels: ['app', ''] })
    const optional = wrapper.findAll('input[type="checkbox"]').find(input => input.element.parentElement?.textContent?.includes('replicas'))
    await optional!.setValue(true)
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({ kind: 'Pod', name: 'api', labels: ['app'], replicas: 1 })
    expect(emitted).toHaveLength(0)
    wrapper.unmount()
  })
})
