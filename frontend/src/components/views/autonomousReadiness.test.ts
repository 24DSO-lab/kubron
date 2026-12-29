// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { summarizeAutonomyConfiguration, summarizeLocalPermissionGrants } from './autonomousReadiness'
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

describe('summarizeAuthorizationGrants', () => {
  it('distinguishes expiry, revocation and stale principal revision state', async () => {
    const { summarizeAuthorizationGrants } = await import('./autonomousReadiness')
    const now = Date.parse('2026-12-29T00:00:00Z')
    const result = summarizeAuthorizationGrants([
      { ID: 'valid', State: 'active', ExpiresAt: '2027-01-20T00:00:00Z', principalID: 'svc-a', principalState: 'active' },
      { ID: 'soon', State: 'active', ExpiresAt: '2027-01-02T00:00:00Z', principalID: 'svc-b', principalState: 'active' },
      { ID: 'expired', State: 'active', ExpiresAt: '2026-12-28T00:00:00Z', principalID: 'svc-c', principalState: 'active' },
      { ID: 'revoked', State: 'revoked', ExpiresAt: '2027-02-01T00:00:00Z', principalID: 'svc-d', principalState: 'active' },
      { ID: 'inactive', State: 'active', ExpiresAt: '2027-02-01T00:00:00Z', principalID: 'svc-e', principalState: 'revoked' },
      { ID: 'stale', State: 'active', ExpiresAt: '2027-02-01T00:00:00Z', PrincipalRevision: 4, principalRevision: 5, principalID: 'svc-f', principalState: 'active' },
    ], now)
    expect(result).toMatchObject({ unexpired: 1, expiringSoon: 1, expired: 1, revoked: 1, unknown: 2 })
    expect(result.items.map(item => item.status)).toEqual(['unexpired', 'expiring-soon', 'expired', 'revoked', 'principal-inactive', 'principal-stale'])
  })
})

describe('summarizeLocalPermissionGrants', () => {
  it('classifies expiry and principal revision using current owner-scoped metadata', () => {
    const now = Date.parse('2026-12-29T00:00:00Z')
    const result = summarizeLocalPermissionGrants([
      { ID: 'grant-active', PrincipalID: 'service-a', State: 'active', ExpiresAt: '2027-01-20T00:00:00Z', PrincipalRevision: 3, principalRevision: 3, principalState: 'active' },
      { ID: 'grant-expiring', PrincipalID: 'service-a', State: 'active', ExpiresAt: '2026-12-31T00:00:00Z', PrincipalRevision: 3, principalRevision: 3, principalState: 'active' },
      { ID: 'grant-stale', PrincipalID: 'service-a', State: 'active', ExpiresAt: '2027-01-20T00:00:00Z', PrincipalRevision: 2, principalRevision: 3, principalState: 'active' },
      { ID: 'grant-revoked', PrincipalID: 'service-a', State: 'revoked', ExpiresAt: '2027-01-20T00:00:00Z', PrincipalRevision: 3, principalRevision: 3, principalState: 'active' },
    ], now)
    expect(result.unexpired).toBe(1)
    expect(result.expiringSoon).toBe(1)
    expect(result.revoked).toBe(1)
    expect(result.unknown).toBe(1)
    expect(result.items.find(item => item.id === 'grant-stale')?.status).toBe('principal-stale')
  })
})
