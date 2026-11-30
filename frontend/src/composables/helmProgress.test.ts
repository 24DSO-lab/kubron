// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { summarizeHelmProgress } from './helmProgress'

describe('summarizeHelmProgress', () => {
  it('groups created resources by kind and counts expected resources', () => {
    const summary = summarizeHelmProgress([
      'Created resource via patch namespace= name=flux-role gvk=rbac.authorization.k8s.io/v1, Kind=ClusterRole',
      'Created resource via patch namespace=flux name=flux-service gvk=/v1, Kind=Service',
      'Created resource via patch namespace=flux name=flux-deployment gvk=apps/v1, Kind=Deployment',
      'Created resource via patch namespace=flux name=flux-deployment-2 gvk=apps/v1, Kind=Deployment',
      'waiting for resources count=124 timeout=5m0s',
    ])

    expect(summary.createdCount).toBe(4)
    expect(summary.createdByKind).toEqual([
      { kind: 'Deployment', count: 2 },
      { kind: 'ClusterRole', count: 1 },
      { kind: 'Service', count: 1 },
    ])
    expect(summary.expectedCount).toBe(124)
    expect(summary.waitingResources).toEqual([])
  })

  it('deduplicates repeated readiness messages and keeps the latest status', () => {
    const summary = summarizeHelmProgress([
      'waiting for resource namespace= name=alerts.notification.toolkit.fluxcd.io kind=CustomResourceDefinition expectedStatus=Current actualStatus=Unknown',
      'waiting for resource namespace= name=alerts.notification.toolkit.fluxcd.io kind=CustomResourceDefinition expectedStatus=Current actualStatus=Unknown',
      'waiting for resource namespace=flux name=flux-automation-controller kind=Deployment expectedStatus=Current actualStatus=Unknown',
      'waiting for resource namespace=flux name=flux-automation-controller kind=Deployment expectedStatus=Current actualStatus=InProgress',
    ])

    expect(summary.waitingResources).toEqual([
      {
        namespace: '',
        name: 'alerts.notification.toolkit.fluxcd.io',
        kind: 'CustomResourceDefinition',
        actualStatus: 'Unknown',
        occurrences: 2,
      },
      {
        namespace: 'flux',
        name: 'flux-automation-controller',
        kind: 'Deployment',
        actualStatus: 'InProgress',
        occurrences: 2,
      },
    ])
  })

  it('returns an empty summary for unrelated or empty log lines', () => {
    expect(summarizeHelmProgress(['', 'installing chart'])).toEqual({
      createdCount: 0,
      createdByKind: [],
      expectedCount: null,
      waitingResources: [],
    })
  })
})
