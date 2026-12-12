// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineResource } from '../types'
import type { k8s } from '../../../wailsjs/go/models'
import { callApp } from '../wails'
import { flatNameCol, flatNsCol, ageCol, controlledByProp, managedByProp } from './common'
import EndpointSliceEntriesSection from '../../components/resource/sections/EndpointSliceEntriesSection.vue'

export const endpointSlice = defineResource<k8s.EndpointSliceInfo>({
  id: 'endpointslice',
  kind: 'EndpointSlice',
  view: 'endpointslices',
  title: 'EndpointSlices',
  namespaced: true,
  nav: { group: 'network', label: 'Endpoint Slices' },
  autoRefresh: true,

  columns: [
    flatNameCol,
    { ...flatNsCol, link: e => e.namespace ? { id: 'namespace', ns: '', name: e.namespace } : null },
    { key: 'addressType', label: 'defs.columns.addressType' },
    { key: 'ports', label: 'defs.columns.ports', formatter: e => (e.ports ?? []).join(', ') || '—' },
        { key: 'endpointList', label: 'defs.columns.endpoints', formatter: e => e.endpointList || '<none>' },
    ageCol,
  ],

  properties: [
    {
      label: 'defs.props.service',
      value: e => e.service,
      link: e => (e.service ? { id: 'service', ns: e.namespace, name: e.service } : null),
    },
    { label: 'defs.columns.addressType', value: e => e.addressType },
    { label: 'defs.columns.ports', value: e => (e.ports ?? []).join(', ') },
    { label: 'defs.props.readyEndpoints', value: e => e.endpoints },
    controlledByProp,
    managedByProp,
  ],
  sections: [EndpointSliceEntriesSection],

  api: {
    list: ns => callApp('GetEndpointSlices', ns),
    remove: (ns, name) => callApp('DeleteResource', 'endpointslice', ns, name),
  },
})