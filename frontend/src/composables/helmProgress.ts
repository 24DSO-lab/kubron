// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

export interface HelmProgressResource {
  namespace: string
  name: string
  kind: string
  actualStatus: string
  occurrences: number
}

export interface HelmProgressSummary {
  createdCount: number
  createdByKind: Array<{ kind: string; count: number }>
  expectedCount: number | null
  waitingResources: HelmProgressResource[]
}

/** Parse Helm's structured slog lines into a compact, user-oriented progress summary. */
export function summarizeHelmProgress(lines: string[]): HelmProgressSummary {
  const created = new Map<string, number>()
  const waiting = new Map<string, HelmProgressResource>()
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
  }
}
