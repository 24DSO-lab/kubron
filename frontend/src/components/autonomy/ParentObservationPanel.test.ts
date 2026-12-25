// @vitest-environment happy-dom
// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'

const api = vi.hoisted(() => ({ list: vi.fn(), children: vi.fn(), evidence: vi.fn(), steps: vi.fn() }))
vi.mock('../../platform/parentObservation', () => ({ parentObservation: api }))
import ParentObservationPanel from './ParentObservationPanel.vue'

const owner = { kind: 'team', organizationId: 'org', teamId: 'team-a' }
const parent = { parentId: 'parent-a', owner, state: 'partially_succeeded' }
const child = (slotId: string, state: string) => ({
  slotId, clusterId: 'cluster-' + slotId, wave: 1, owner, state,
  run: { runId: 'run-' + slotId, succeeded: 1, totalSteps: 2, failed: 1, blocked: 0, unknown: 0 },
})
let wrapper: VueWrapper
const click = async (label: string) => {
  const el = wrapper.findAll('button, a').find(e => e.text() === label)!
  await el.trigger('click')
  await flushPromises()
}
describe('parent observation', () => {
  beforeEach(async () => {
    vi.resetAllMocks()
    api.list.mockResolvedValue({ result: 'ok', items: [parent] })
    api.children.mockResolvedValue({ result: 'ok', items: [child('a', 'failed')], nextCursor: 'page-2' })
    wrapper = mount(ParentObservationPanel, { global: {
      plugins: [createI18n({ legacy: false, locale: 'en', messages: { en: {} } })],
      mocks: { $t: (key: string) => key },
    } })
    await flushPromises()
  })
  afterEach(() => wrapper.unmount())

  it('shows server outcomes and pages children without hiding failures', async () => {
    expect(wrapper.text()).toContain('parentObservation.state.partially_succeeded')
    await click('parentObservation.children')
    expect(wrapper.text()).toContain('parentObservation.state.failed')
    api.children.mockResolvedValueOnce({ result: 'ok', items: [child('b', 'unknown')] })
    await click('parentObservation.more')
    expect(api.children).toHaveBeenLastCalledWith('parent-a', 'page-2')
    expect(wrapper.text()).toContain('parentObservation.state.unknown')
    expect(wrapper.text()).toContain('cluster-a')
  })

  it('clears stale data after network loss or revoked access', async () => {
    await click('parentObservation.children')
    api.children.mockRejectedValueOnce(new Error('offline'))
    await click('parentObservation.more')
    expect(wrapper.text()).toContain('parentObservation.unavailable')
    expect(wrapper.text()).not.toContain('cluster-a')
    expect(wrapper.text()).not.toContain('parent-a')
  })

  it('loads scoped evidence and run steps', async () => {
    await click('parentObservation.children')
    api.evidence.mockResolvedValueOnce({ result: 'ok', evidence: {
      planId: 'plan-a', runId: 'run-a', planAuditId: 'audit-a', approvals: [], stepAuditIds: ['audit-step'],
    } })
    await click('parentObservation.evidence')
    expect(api.evidence).toHaveBeenCalledWith('parent-a', 'a', '')
    expect(wrapper.text()).toContain('audit-step')
    api.steps.mockResolvedValueOnce({ result: 'ok', items: [{ stepId: 's', ordinal: 1, actionId: 'scale', state: 'failed' }] })
    await click('run-a')
    expect(api.steps).toHaveBeenCalledWith('run-a', '')
    expect(wrapper.text()).toContain('scale')
  })
})
