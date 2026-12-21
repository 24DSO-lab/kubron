// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { compactHelmLog, emptyHelmProgressSummary, mergeHelmProgressSummary, summarizeHelmProgress } from './helmProgress'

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
    expect(summary.diagnostics).toEqual([])
    expect(summary.diagnosticNotes).toEqual([])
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
    expect(summary.diagnostics).toEqual([])
    expect(summary.diagnosticNotes).toEqual([])
  })

  it('accumulates progress across batches even when the live log is trimmed', () => {
    const first = mergeHelmProgressSummary(emptyHelmProgressSummary(), [
      'Created resource via patch namespace=flux name=flux-deployment gvk=apps/v1, Kind=Deployment',
      'waiting for resource namespace=flux name=flux-automation-controller kind=Deployment expectedStatus=Current actualStatus=Unknown',
    ])
    const second = mergeHelmProgressSummary(first, [
      'waiting for resource namespace=flux name=flux-automation-controller kind=Deployment expectedStatus=Current actualStatus=InProgress',
      'Kubernetes container diagnostic namespace=flux pod=flux-automation-controller-abc container=manager state=CrashLoopBackOff restarts=3',
    ])

    expect(second.createdCount).toBe(1)
    expect(second.createdByKind).toEqual([{ kind: 'Deployment', count: 1 }])
    expect(second.waitingResources).toEqual([{
      namespace: 'flux',
      name: 'flux-automation-controller',
      kind: 'Deployment',
      actualStatus: 'InProgress',
      occurrences: 2,
    }])
    expect(second.diagnostics).toEqual([{
      type: 'container',
      namespace: 'flux',
      name: 'flux-automation-controller-abc/manager',
      reason: 'CrashLoopBackOff',
      message: 'restarts=3',
    }])
  })

  it('parses Kubernetes container, Pod and Warning Event findings', () => {
    const summary = summarizeHelmProgress([
      'Kubernetes container diagnostic namespace=flux pod=flux-source-controller-abc container=manager state=ImagePullBackOff restarts=0',
      'Kubernetes pod diagnostic namespace=flux name=flux-source-controller-abc status=Pending ready=0/1 node=',
      'Kubernetes warning diagnostic namespace=flux object=Pod/flux-source-controller-abc reason=Failed count=2 message=Failed to pull image',
    ])

    expect(summary.diagnostics).toEqual([
      {
        type: 'container',
        namespace: 'flux',
        name: 'flux-source-controller-abc/manager',
        reason: 'ImagePullBackOff',
        message: 'restarts=0',
      },
      {
        type: 'pod',
        namespace: 'flux',
        name: 'flux-source-controller-abc',
        reason: 'Pending',
        message: 'ready=0/1',
      },
      {
        type: 'event',
        namespace: 'flux',
        name: 'Pod/flux-source-controller-abc',
        reason: 'Failed',
        message: 'Failed to pull image (×2)',
      },
    ])
  })

  it('returns an empty summary for unrelated or empty log lines', () => {
    expect(summarizeHelmProgress(['', 'installing chart'])).toEqual({
      createdCount: 0,
      createdByKind: [],
      expectedCount: null,
      waitingResources: [],
      diagnostics: [],
      diagnosticNotes: [],
    })
  })
})

describe('compactHelmLog', () => {
  it('groups identical records and keeps their first-seen order', () => {
    expect(compactHelmLog([
      'waiting for resources count=124',
      'waiting for resource namespace=flux name=source-controller kind=Deployment expectedStatus=Current actualStatus=InProgress',
      'waiting for resources count=124',
      'waiting for resource namespace=flux name=source-controller kind=Deployment expectedStatus=Current actualStatus=InProgress',
      'Created resource via patch namespace=flux name=source-controller gvk=apps/v1, Kind=Deployment',
    ])).toEqual([
      'waiting for resources count=124 (×2)',
      'waiting for resource namespace=flux name=source-controller kind=Deployment expectedStatus=Current actualStatus=InProgress (×2)',
      'Created resource via patch namespace=flux name=source-controller gvk=apps/v1, Kind=Deployment',
    ])
  })

  it('returns an empty list for an empty log', () => {
    expect(compactHelmLog([])).toEqual([])
  })
})
