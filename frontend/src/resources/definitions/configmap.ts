// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineAsyncComponent } from 'vue'
import { defineResource } from '../types'
import type { k8s } from '../../../wailsjs/go/models'
import { callApp } from '../wails'
import { flatNameCol, flatNsCol, ageCol, controlledByProp, managedByProp } from './common'
const ConfigMapDataSection = defineAsyncComponent(() => import('../../components/resource/sections/ConfigMapDataSection.vue'))

export const configMap = defineResource<k8s.ConfigMapInfo, k8s.ConfigMapInfo>({
  id: 'configmap',
  kind: 'ConfigMap',
  view: 'configmaps',
  title: 'ConfigMaps',
  // icon: 'configmap',
  namespaced: true,
  nav: { group: 'config', label: 'Config Maps' },

  autoRefresh: true,
  columns: [flatNameCol, { ...flatNsCol, link: c => c.namespace ? { id: 'namespace', ns: '', name: c.namespace } : null }, { key: 'dataCount', label: 'defs.columns.keys' }, ageCol],

  properties: [controlledByProp, managedByProp],

  tabs: [
    { id: 'data', label: 'defs.tabs.data', component: ConfigMapDataSection },
  ],

  api: {
    list: ns => callApp('GetConfigMaps', ns),
    get: (ns, n) => callApp('GetConfigMapDetail', ns, n), // в detail приходит data
    remove: (ns, n) => callApp('DeleteResource', 'configmap', ns, n),
  },
})
