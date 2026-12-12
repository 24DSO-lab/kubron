// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineResource, type Item } from '../types'
import { investigateAction } from '../investigateAction'
import type { k8s } from '../../../wailsjs/go/models'
import { callApp } from '../wails'
import { flatNameCol, flatNsCol, ageCol, controlledByProp, managedByProp } from './common'
import { badgeClass, statusColor } from '../status'
import PVCMetricsSection from '../../components/resource/sections/PVCMetricsSection.vue'
import PVCSelectorSection from '../../components/resource/sections/PVCSelectorSection.vue'
import { expandAccessModes } from '../utils'

const size = (p: Item<k8s.PVCInfo>): string => p.requested || p.capacity || ''
const scLink = (p: Item<k8s.PVCInfo>) => (p.storageClass ? { id: 'storageclass', ns: '', name: p.storageClass } : null)

export const persistentVolumeClaim = defineResource<k8s.PVCInfo>({
  id: 'persistentvolumeclaim',
  kind: 'PersistentVolumeClaim',
  actions: [investigateAction('PersistentVolumeClaim')],
  view: 'pvc',
  title: 'PersistentVolumeClaims',
  namespaced: true,
  nav: { group: 'storage', label: 'Persistent Volume Claims' },
  autoRefresh: true,

  // Как в списке-образце: Name, Namespace, Storage class, Size, Pods, Age, Status
  columns: [
    flatNameCol,
    { ...flatNsCol, link: p => p.namespace ? { id: 'namespace', ns: '', name: p.namespace } : null },
    { key: 'storageClass', label: 'defs.columns.storageClass', link: scLink },
    { key: 'size', label: 'defs.columns.size', formatter: size },
    {
      key: 'pods',
      label: 'defs.columns.pods',
      formatter: p => (p.pods ?? []).join(', ') || '—',
      link: p => (p.pods?.length === 1 ? { id: 'pod', ns: p.namespace, name: p.pods[0] } : null),
    },
    ageCol,
    { key: 'status', label: 'common.status', colorFn: p => statusColor(p.status) },
  ],

  headSections: [PVCMetricsSection],

  // Name / Namespace / Age / Created выводит шапка панели; Labels и Annotations — общие секции
  properties: [
    { label: 'defs.props.finalizers', value: p => (p.finalizers ?? []).join(', ') },
    { label: 'defs.props.accessModes', value: p => expandAccessModes(p.accessModes) },
    { label: 'defs.props.storageClassName', value: p => p.storageClass, link: scLink },
    { label: 'defs.props.storage', value: size },
    { label: 'defs.props.volumeMode', value: p => p.volumeMode },
    {
      label: 'defs.props.volume',
      value: p => p.volume,
      link: p => (p.volume ? { id: 'persistentvolume', ns: '', name: p.volume } : null),
    },
    {
      label: 'defs.columns.pods',
      value: () => null,
      links: p => (p.pods ?? []).map((n: string) => ({ id: 'pod', ns: p.namespace, name: n })),
    },
    { label: 'common.status', value: p => p.status, badge: p => badgeClass(p.status) },
    controlledByProp,
    managedByProp,
  ],
  sections: [PVCSelectorSection],

  api: {
    list: ns => callApp('GetPersistentVolumeClaims', ns),
    remove: (ns, name) => callApp('DeleteResource', 'persistentvolumeclaim', ns, name),
  },
})