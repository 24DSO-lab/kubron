// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { callServer, type ParentListReply, type ChildListReply, type ParentEvidenceReply,
  type StepListReply } from './remoteServer'
import { BUILD_HEADER, BUILD_ID } from './build'

async function read<T>(path: string, query: Record<string, string>): Promise<T> {
  const params = new URLSearchParams(query)
  const response = await fetch(path + '?' + params, {
    credentials: 'same-origin', headers: { Accept: 'application/json', [BUILD_HEADER]: BUILD_ID },
  })
  if (!response.ok) throw new Error('Observation unavailable')
  return { ...await response.json(), result: 'ok' } as T
}

export const parentObservation = {
  list(cursor = ''): Promise<ParentListReply> {
    return import.meta.env.VITE_TARGET === 'web'
      ? read('/api/parents', { limit: '20', cursor })
      : callServer('ListParents', 20, cursor)
  },
  children(id: string, cursor = ''): Promise<ChildListReply> {
    return import.meta.env.VITE_TARGET === 'web'
      ? read('/api/parents/' + encodeURIComponent(id) + '/children', { limit: '50', cursor })
      : callServer('ListParentChildren', id, 50, cursor)
  },
  evidence(id: string, slot: string, cursor = ''): Promise<ParentEvidenceReply> {
    return import.meta.env.VITE_TARGET === 'web'
      ? read('/api/parents/' + encodeURIComponent(id) + '/evidence', { slot, cursor })
      : callServer('GetParentEvidence', id, slot, cursor)
  },
  steps(id: string, cursor = ''): Promise<StepListReply> {
    return import.meta.env.VITE_TARGET === 'web'
      ? read('/api/runs/' + encodeURIComponent(id) + '/steps', { limit: '100', cursor })
      : callServer('ListRunSteps', id, 100, cursor)
  },
}
