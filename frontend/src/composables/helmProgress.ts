// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

export interface HelmProgressResource {
  namespace: string
  name: string
  kind: string
  actualStatus: string
  occurrences: number
}

export interface HelmProgressDiagnostic {
  type: 'container' | 'pod' | 'event'
  namespace: string
  name: string
  reason: string
  message: string
}

export interface HelmProgressSummary {
  createdCount: number
  createdByKind: Array<{ kind: string; count: number }>
  expectedCount: number | null
  waitingResources: HelmProgressResource[]
  diagnostics: HelmProgressDiagnostic[]
  diagnosticNotes: string[]
}

/** Collapse identical log records while retaining the number of occurrences. */
export function compactHelmLog(lines: string[]): string[] {
  const counts = new Map<string, number>()
  const order: string[] = []
  for (const line of lines) {
    if (!counts.has(line)) order.push(line)
    counts.set(line, (counts.get(line) ?? 0) + 1)
  }
  return order.map(line => {
    const count = counts.get(line) ?? 1
    return count > 1 ? line + ' (×' + count + ')' : line
  })
}

export function emptyHelmProgressSummary(): HelmProgressSummary {
  return {
    createdCount: 0,
    createdByKind: [],
    expectedCount: null,
    waitingResources: [],
    diagnostics: [],
    diagnosticNotes: [],
  }
}

export function mergeHelmProgressSummary(current: HelmProgressSummary, lines: string[]): HelmProgressSummary {
  const update = summarizeHelmProgress(lines)
  const createdByKind = new Map<string, number>(current.createdByKind.map(item => [item.kind, item.count] as const))
  for (const item of update.createdByKind) {
    createdByKind.set(item.kind, (createdByKind.get(item.kind) ?? 0) + item.count)
  }

  const waiting = new Map<string, HelmProgressResource>(current.waitingResources.map(item => [
    [item.namespace, item.kind, item.name].join('/'),
    { ...item },
  ] as const))
  for (const item of update.waitingResources) {
    const key = [item.namespace, item.kind, item.name].join('/')
    const previous = waiting.get(key)
    waiting.set(key, {
      ...item,
      occurrences: (previous?.occurrences ?? 0) + item.occurrences,
    })
  }

  const diagnosticKeys = new Set(current.diagnostics.map(item => [item.type, item.name, item.reason, item.message].join('/')))
  const diagnostics = [...current.diagnostics]
  for (const item of update.diagnostics) {
    const key = [item.type, item.name, item.reason, item.message].join('/')
    if (!diagnosticKeys.has(key)) {
      diagnosticKeys.add(key)
      diagnostics.push(item)
    }
  }

  return {
    createdCount: current.createdCount + update.createdCount,
    createdByKind: [...createdByKind.entries()]
      .map(([kind, count]) => ({ kind, count }))
      .sort((a, b) => b.count - a.count || a.kind.localeCompare(b.kind)),
    expectedCount: update.expectedCount ?? current.expectedCount,
    waitingResources: [...waiting.values()],
    diagnostics,
    diagnosticNotes: [...new Set([...current.diagnosticNotes, ...update.diagnosticNotes])],
  }
}

/** Parse Helm's structured slog lines into a compact, user-oriented progress summary. */
export function summarizeHelmProgress(lines: string[]): HelmProgressSummary {
  const created = new Map<string, number>()
  const waiting = new Map<string, HelmProgressResource>()
  const diagnostics: HelmProgressDiagnostic[] = []
  const diagnosticNotes: string[] = []
  let expectedCount: number | null = null
  let createdCount = 0

  for (const line of lines) {
    const createdMatch = line.match(/^Created resource via patch namespace=(.*?) name=(\S+) gvk=.*?, Kind=(.+)$/)
    if (createdMatch) {
      createdCount++
      const kind = createdMatch[3].trim()
      created.set(kind, (created.get(kind) ?? 0) + 1)
      continue
    }

    const countMatch = line.match(/^waiting for resources count=(\d+)/)
    if (countMatch) {
      expectedCount = Number(countMatch[1])
      continue
    }

    const waitMatch = line.match(/^waiting for resource namespace=(.*?) name=(\S+) kind=(\S+) expectedStatus=(\S+) actualStatus=(\S+)$/)
    if (waitMatch) {
      const [, namespace, name, kind, , actualStatus] = waitMatch
      const key = [namespace, kind, name].join('/')
      const previous = waiting.get(key)
      waiting.set(key, {
        namespace,
        name,
        kind,
        actualStatus,
        occurrences: (previous?.occurrences ?? 0) + 1,
      })
      continue
    }

    const containerDiagnostic = line.match(/^Kubernetes container diagnostic namespace=(\S+) pod=(\S+) container=(\S+) state=(\S+) restarts=(\d+)$/)
    if (containerDiagnostic) {
      diagnostics.push({
        type: 'container',
        namespace: containerDiagnostic[1],
        name: containerDiagnostic[2] + '/' + containerDiagnostic[3],
        reason: containerDiagnostic[4],
        message: 'restarts=' + containerDiagnostic[5],
      })
      continue
    }

    const podDiagnostic = line.match(/^Kubernetes pod diagnostic namespace=(\S+) name=(\S+) status=(\S+) ready=(\S+) node=(.*)$/)
    if (podDiagnostic) {
      diagnostics.push({
        type: 'pod',
        namespace: podDiagnostic[1],
        name: podDiagnostic[2],
        reason: podDiagnostic[3],
        message: 'ready=' + podDiagnostic[4] + (podDiagnostic[5] ? ' node=' + podDiagnostic[5] : ''),
      })
      continue
    }

    const eventDiagnostic = line.match(/^Kubernetes warning diagnostic namespace=(\S+) object=(\S+) reason=(\S+) count=(\d+) message=(.*)$/)
    if (eventDiagnostic) {
      diagnostics.push({
        type: 'event',
        namespace: eventDiagnostic[1],
        name: eventDiagnostic[2],
        reason: eventDiagnostic[3],
        message: eventDiagnostic[5] + (Number(eventDiagnostic[4]) > 1 ? ' (×' + eventDiagnostic[4] + ')' : ''),
      })
      continue
    }

    if (line.startsWith('Kubernetes diagnostics unavailable') || line.startsWith('Kubernetes diagnostics:')) {
      diagnosticNotes.push(line)
    }
  }

  return {
    createdCount,
    createdByKind: [...created.entries()]
      .map(([kind, count]) => ({ kind, count }))
      .sort((a, b) => b.count - a.count || a.kind.localeCompare(b.kind)),
    expectedCount,
    waitingResources: [...waiting.values()].sort((a, b) => {
      const statusOrder = (status: string) => status === 'Unknown' ? 0 : status === 'InProgress' ? 1 : 2
      return statusOrder(a.actualStatus) - statusOrder(b.actualStatus) || a.kind.localeCompare(b.kind) || a.name.localeCompare(b.name)
    }),
    diagnostics,
    diagnosticNotes,
  }
}
