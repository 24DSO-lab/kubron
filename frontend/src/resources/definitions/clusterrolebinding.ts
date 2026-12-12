// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineResource } from '../types'
import type { K8sRoleBinding } from '../k8sObjects'
import { callApp } from '../wails'
import { nameCol, ageCol, controlledByProp, managedByProp } from './common'
import BindingSection from '../../components/resource/sections/BindingSection.vue'

export const clusterRoleBinding = defineResource<K8sRoleBinding>({
  id: 'clusterrolebinding',
  kind: 'ClusterRoleBinding',
  view: 'clusterrolebindings',
  title: 'Cluster Role Bindings',
  // icon: 'bind-role',
  namespaced: false,
  nav: { group: 'access', label: 'Cluster Role Bindings' },
  columns: [nameCol, ageCol],
  properties: [controlledByProp, managedByProp],
  sections: [BindingSection],
  api: {
    list: () => callApp('GetClusterRoleBindings'),
    remove: (_ns, n) => callApp('DeleteResource', 'clusterrolebinding', '', n),
  },
})
