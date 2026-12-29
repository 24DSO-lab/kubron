// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

export interface AutonomousOwnerScope {
  kind: string
  orgId: string
  teamId?: string
}

// Trigger sources are Organization-owned even while the workspace is scoped to a Team.
// Resolve the Organization belonging to the selected scope, never an arbitrary first match.
export function organizationOwnerFor(
  selected: AutonomousOwnerScope | null | undefined,
  owners: AutonomousOwnerScope[],
): AutonomousOwnerScope | null {
  if (!selected) return null
  return owners.find(owner => owner.kind === 'organization' && owner.orgId === selected.orgId) ?? null
}
