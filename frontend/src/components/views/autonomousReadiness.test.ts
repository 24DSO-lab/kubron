// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { summarizeAutonomyConfiguration } from './autonomousReadiness'
describe('summarizeAutonomyConfiguration', () => {
  it('counts active configuration and resolves binding Profile state', () => {
    const result = summarizeAutonomyConfiguration({
      policies: [{ ID: 'p1', Lifecycle: 'active' }, { ID: 'p2', Lifecycle: 'deactivated' }],
      profiles: [{ ID: 'profile-active', Lifecycle: 'active' }, { ID: 'profile-off', Lifecycle: 'deactivated' }],
      bindings: [
        { ID: 'b1', ProfileID: 'profile-active', Lifecycle: 'active' },
        { ID: 'b2', ProfileID: 'profile-off', Lifecycle: 'active' },
        { ID: 'b3', ProfileID: 'missing-profile', Lifecycle: 'deactivated' },
      ],
    })
    expect(result).toMatchObject({ activePolicies: 1, activeProfiles: 1, activeBindings: 2, unresolvedBindings: 1 })
    expect(result.bindings.map(item => item.profileState)).toEqual(['active', 'deactivated', 'missing'])
  })
  it('returns an empty summary for unavailable configuration', () => {
    expect(summarizeAutonomyConfiguration(null)).toEqual({ activePolicies: 0, activeProfiles: 0, activeBindings: 0, unresolvedBindings: 0, bindings: [] })
  })
})
