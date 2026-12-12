// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineResource } from '../types'
import type { K8sServiceAccount } from '../k8sObjects'
import { callApp } from '../wails'
import { nameCol, nsCol, ageCol, controlledByProp, managedByProp } from './common'

export const serviceAccount = defineResource<K8sServiceAccount>({
  id: 'serviceaccount',
  kind: 'ServiceAccount',
  view: 'serviceaccounts',
  title: 'Service Accounts',
  // icon: 'service-account',
  namespaced: true,
  nav: { group: 'access', label: 'Service Accounts' },
  columns: [nameCol, { ...nsCol, link: r => r.metadata?.namespace ? { id: 'namespace', ns: '', name: r.metadata.namespace } : null }, ageCol],
  // TODO: сверить поля с ServiceAccountDetailPanel (secrets / imagePullSecrets)
  properties: [
    { label: 'defs.props.secrets', value: r => r.secrets?.length ?? 0 },
    { label: 'defs.props.imagePullSecrets', value: r => r.imagePullSecrets?.length ?? 0 },
    controlledByProp,
    managedByProp,
  ],
  api: {
    list: ns => callApp('GetServiceAccounts', ns),
    get: (ns, n) => callApp('GetServiceAccountDetail', ns, n),
    remove: (ns, n) => callApp('DeleteResource', 'serviceaccount', ns, n),
  },
})
