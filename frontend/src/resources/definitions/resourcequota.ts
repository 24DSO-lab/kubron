// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineResource } from '../types'
import type { k8s } from '../../../wailsjs/go/models'
import { callApp } from '../wails'
import { flatNameCol, flatNsCol, ageCol, controlledByProp, managedByProp } from './common'
import QuotaUsageSection from '../../components/resource/sections/QuotaUsageSection.vue'

export const resourceQuota = defineResource<k8s.ResourceQuotaInfo>({
  id: 'resourcequota',
  kind: 'ResourceQuota',
  view: 'resourcequotas',
  title: 'ResourceQuotas',
  namespaced: true,
  nav: { group: 'config', label: 'Resource Quotas' },

  autoRefresh: true,

  columns: [
    flatNameCol,
    { ...flatNsCol, link: r => r.namespace ? { id: 'namespace', ns: '', name: r.namespace } : null },
    ageCol,
  ],

  properties: [
    { label: 'defs.props.finalizers', value: q => (q.finalizers ?? []).join(', ') },
    controlledByProp,
    managedByProp,
  ],
  sections: [QuotaUsageSection],

  api: {
    list: ns => callApp('GetResourceQuotas', ns),
    remove: (ns, name) => callApp('DeleteResource', 'resourcequota', ns, name),
  },
})
