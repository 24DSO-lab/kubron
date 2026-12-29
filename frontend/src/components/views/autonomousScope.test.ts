// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { organizationOwnerFor } from './autonomousScope'

const owners = [
  { kind: 'organization', orgId: 'org-a' },
  { kind: 'team', orgId: 'org-a', teamId: 'team-a' },
  { kind: 'organization', orgId: 'org-b' },
  { kind: 'team', orgId: 'org-b', teamId: 'team-b' },
]

describe('organizationOwnerFor', () => {
  it('resolves the organization that owns the selected Team scope', () => {
    expect(organizationOwnerFor(owners[3], owners)).toEqual(owners[2])
  })

  it('returns the selected Organization scope', () => {
    expect(organizationOwnerFor(owners[2], owners)).toEqual(owners[2])
  })

  it('does not silently fall back to another organization', () => {
    expect(organizationOwnerFor({ kind: 'team', orgId: 'org-missing', teamId: 'team-x' }, owners)).toBeNull()
    expect(organizationOwnerFor(null, owners)).toBeNull()
  })
})
