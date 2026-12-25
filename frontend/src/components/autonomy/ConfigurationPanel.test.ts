// @vitest-environment happy-dom
// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import type { AutonomyConfigurationReply } from '../../platform/remoteServer'

const { callServer } = vi.hoisted(() => ({ callServer: vi.fn() }))
vi.mock('../../platform/remoteServer', () => ({ callServer }))
vi.mock('vue-i18n', async importOriginal => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return { ...actual, useI18n: () => ({
    t: (key: string, values?: Record<string, unknown>) => values?.value ? `Unknown value: ${values.value}` : key === 'remoteServer.configuration.enabled' ? 'Required' : key === 'remoteServer.configuration.disabled' ? 'Not required' : key === 'remoteServer.configuration.legacyBudgetValue' ? `Executions: ${values?.executions}; period: ${values?.seconds}s; concurrent: ${values?.concurrent}` : key,
    te: () => false,
  }) }
})
vi.mock('./ResultNotice.vue', () => ({ default: { template: '<div />' } }))

import ConfigurationPanel from './ConfigurationPanel.vue'

const config: AutonomyConfigurationReply = {
  result: 'ok',
  policies: [{
    id: 'policy-1', owner: { kind: 'organization', organizationId: 'org-1' },
    scope: { kind: 'action', organizationId: 'org-1', teamId: 'team-2', clusterId: 'cluster-3', namespace: 'ns-4', workload: 'deploy-5', workloadUid: 'uid-6', objectUid: 'object-7', actionId: 'action-8', actionVersion: 9, targetGroupId: 'group-10' },
    constraints: {
      modeCeiling: 'assisted', allowedActions: [{ id: 'allow-action', version: 11 }], deniedActions: [{ id: 'deny-action', version: 12 }], maxRisk: 73,
      requiredApprovals: ['security-review', 'change-ticket'], budgets: [{ maxExecutions: 13, period: 14_000_000_000, maxConcurrent: 15 }],
      budgetRules: [
        { schemaVersion: 1, id: 'budget-16', owner: { kind: 'organization', organizationId: 'org-1' }, scope: { kind: 'target_group', organizationId: 'org-1', targetGroupId: 'group-17' }, dimension: 'blast_radius', limit: 18, window: { kind: 'none', duration: 0 }, revision: 19, policyRef: 'policy-1', policyRevision: 20, profileRef: 'profile-21', profileRevision: 22, impactActionId: 'scale', impactActionVersion: 23, impactContractRevision: 24, impactContractDigest: 'sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', impactUnit: 'replicas', lifecycle: 'active' },
        { schemaVersion: 1, id: 'budget-calendar-30', owner: { kind: 'organization', organizationId: 'org-1' }, scope: { kind: 'organization', organizationId: 'org-1' }, dimension: 'runs_per_window', limit: 31, window: { kind: 'calendar', duration: 0, calendarUnit: 'week', timeZone: 'America/Toronto' }, revision: 32, policyRef: 'policy-1', policyRevision: 20, lifecycle: 'active' },
      ],
      allowedTimeWindows: [{ startMinute: 60, endMinute: 120, days: [1, 3] }],
      timeWindowRules: [{ schemaVersion: 1, id: 'window-25', revision: 26, timeZone: 'Europe/Amsterdam', days: [2, 4], startMinute: 300, endMinute: 900, crossMidnight: 'none' }],
      requireVerification: true, requireRecovery: true, requireAudit: true,
    },
    revision: 27, lifecycle: 'active', createdAt: '2026-12-23T08:00:00Z', updatedAt: '2026-12-23T08:01:00Z',
  }],
  profiles: [{ id: 'profile-21', owner: { kind: 'organization', organizationId: 'org-1' }, constraints: {
    modeCeiling: 'observe', allowedActions: [], deniedActions: [], maxRisk: 32, requiredApprovals: ['profile-approval'], budgets: [], budgetRules: [], allowedTimeWindows: [], timeWindowRules: [], requireVerification: false, requireRecovery: true, requireAudit: false,
  }, revision: 33, lifecycle: 'active', createdAt: '2026-12-23T08:00:00Z', updatedAt: '2026-12-23T08:01:00Z' }],
  bindings: [{ id: 'binding-28', profileId: 'profile-21', owner: { kind: 'organization', organizationId: 'org-1' }, scope: { kind: 'organization', organizationId: 'org-1' }, revision: 29, lifecycle: 'active', createdAt: '2026-12-23T08:00:00Z', updatedAt: '2026-12-23T08:01:00Z' }],
}

describe('ConfigurationPanel', () => {
  it('renders full constraints, scope, rules, legacy fields, and binding metadata', async () => {
    callServer.mockResolvedValue(config)
    const wrapper = mount(ConfigurationPanel, { global: { mocks: { $t: (key: string) => key } } })
    await flushPromises()
    const text = wrapper.text()
    for (const value of [
      'org-1', 'team-2', 'cluster-3', 'ns-4', 'deploy-5', 'uid-6', 'object-7', 'action-8', '9', 'group-10',
      'security-review', 'change-ticket', 'Required', '73', 'allow-action@11', 'deny-action@12',
      'Executions: 13', '14', '15', '01:00-02:00', 'budget-16', 'blast_radius', '18', 'calendar',
      'policy-1@20', 'profile-21@22', 'scale@23', 'sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', 'replicas',
      'Europe/Amsterdam', '05:00-15:00', 'window-25', 'Unknown value: none', 'budget-calendar-30', 'Unknown value: calendar', 'Unknown value: week', 'America/Toronto',
      'profile-approval', 'Unknown value: observe', 'Not required', '2026-12-23T08:01:00Z', 'binding-28', 'profile-21',
    ]) expect(text).toContain(value)
    expect(callServer).toHaveBeenCalledWith('GetAutonomyConfiguration', false)
    wrapper.unmount()
  })
  it('creates an Organization-owned Policy through the authenticated bridge', async () => {
    callServer.mockImplementation((method: string) => Promise.resolve(method === 'GetAutonomyConfiguration' ? config : { result: 'ok', resource: 'policy', id: 'policy-new', revision: 1 }))
    const wrapper = mount(ConfigurationPanel, { global: { mocks: { $t: (key: string) => key } } })
    await flushPromises()
    const create = wrapper.findAll('button').find(button => button.text() === 'remoteServer.configuration.createPolicy')
    expect(create).toBeDefined()
    await create!.trigger('click')
    await wrapper.find('textarea').setValue(JSON.stringify({
      scope: { kind: 'organization', organizationId: 'org-1' },
      constraints: { modeCeiling: 'observe', allowedActions: null, deniedActions: [], maxRisk: 100, requiredApprovals: [], budgets: [], budgetRules: [], allowedTimeWindows: [], timeWindowRules: [], requireVerification: false, requireRecovery: false, requireAudit: false },
    }))
    const save = wrapper.findAll('button').find(button => button.text() === 'remoteServer.configuration.save')
    await save!.trigger('click')
    await flushPromises()
    expect(callServer).toHaveBeenCalledWith('MutateAutonomyConfiguration', expect.objectContaining({ operation: 'create', resource: 'policy', scope: expect.objectContaining({ organizationId: 'org-1' }) }))
    wrapper.unmount()
  })

  it('updates a Policy using the displayed revision', async () => {
    callServer.mockImplementation((method: string) => Promise.resolve(method === 'GetAutonomyConfiguration' ? config : { result: 'ok', resource: 'policy', id: 'policy-1', revision: 28 }))
    const wrapper = mount(ConfigurationPanel, { global: { mocks: { $t: (key: string) => key } } })
    await flushPromises()
    const edit = wrapper.findAll('button').find(button => button.text() === 'remoteServer.configuration.edit')
    await edit!.trigger('click')
    const save = wrapper.findAll('button').find(button => button.text() === 'remoteServer.configuration.save')
    await save!.trigger('click')
    await flushPromises()
    expect(callServer).toHaveBeenCalledWith('MutateAutonomyConfiguration', expect.objectContaining({ operation: 'update', resource: 'policy', id: 'policy-1', expectedRevision: 27 }))
    wrapper.unmount()
  })

})
