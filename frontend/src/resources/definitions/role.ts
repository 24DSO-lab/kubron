// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineResource } from '../types'
import type { K8sRole } from '../k8sObjects'
import { callApp } from '../wails'
import { nameCol, nsCol, ageCol, controlledByProp, managedByProp } from './common'
import RulesSection from '../../components/resource/sections/RulesSection.vue'

export const role = defineResource<K8sRole>({
  id: 'role',
  kind: 'Role',
  view: 'roles',
  title: 'Roles',
  // icon: 'cluster-role',
  namespaced: true,
  nav: { group: 'access', label: 'Roles' },
  columns: [nameCol, { ...nsCol, link: r => r.metadata?.namespace ? { id: 'namespace', ns: '', name: r.metadata.namespace } : null }, ageCol],
  properties: [{ label: 'defs.columns.rules', value: r => r.rules?.length ?? 0 }, controlledByProp, managedByProp],
  sections: [RulesSection],
  api: {
    list: ns => callApp('GetRoles', ns),
    remove: (ns, n) => callApp('DeleteResource', 'role', ns, n),
  },
})
