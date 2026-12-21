// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineResource } from '../types'
import type { k8s } from '../../../wailsjs/go/models'
import { callApp } from '../wails'
import { flatNameCol, flatNsCol, ageCol, controlledByProp, managedByProp } from './common'
import ConditionsSection from '../../components/resource/sections/ConditionsSection.vue'
import PVCSelectorSection from '../../components/resource/sections/PVCSelectorSection.vue'

export const podDisruptionBudget = defineResource<k8s.PDBInfo>({
  id: 'poddisruptionbudget',
  kind: 'PDB',
  view: 'pdb',
  title: 'PodDisruptionBudgets',
  namespaced: true,
  nav: { group: 'config', label: 'Pod Disruption Budgets' },

  autoRefresh: true,

  columns: [
    flatNameCol,
    { ...flatNsCol, link: p => p.namespace ? { id: 'namespace', ns: '', name: p.namespace } : null },
    { key: 'minAvailable', label: 'defs.columns.minAvailable' },
    { key: 'maxUnavailable', label: 'defs.columns.maxUnavailable' },
    { key: 'currentHealthy', label: 'defs.columns.currentHealthy' },
    { key: 'desiredHealthy', label: 'defs.columns.desiredHealthy' },
    { key: 'disruptionsAllowed', label: 'defs.columns.allowedDisruptions' },
    ageCol,
  ],

  properties: [
    { label: 'defs.columns.minAvailable', value: p => p.minAvailable },
    { label: 'defs.columns.maxUnavailable', value: p => p.maxUnavailable },
    { label: 'defs.columns.currentHealthy', value: p => p.currentHealthy },
    { label: 'defs.columns.desiredHealthy', value: p => p.desiredHealthy },
    { label: 'defs.columns.allowedDisruptions', value: p => p.disruptionsAllowed },
    { label: 'defs.props.expectedPods', value: p => p.expectedPods },
    { label: 'defs.props.unhealthyPodEviction', value: p => p.unhealthyPodEvictionPolicy },
    { label: 'defs.props.finalizers', value: p => (p.finalizers ?? []).join(', ') },
    controlledByProp,
    managedByProp,
  ],
  sections: [ConditionsSection, PVCSelectorSection],

  api: {
    list: ns => callApp('GetPodDisruptionBudgets', ns),
    remove: (ns, name) => callApp('DeleteResource', 'poddisruptionbudget', ns, name),
  },
})
