<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div class="rd-section">
    <div class="rd-section-title">{{ $t('argo.resources.workloads') }}</div>
    <ResourcesTable :rows="workloads" kinds-clickable @open="emit('open', $event)" />
  </div>
  <div class="rd-section">
    <div class="rd-section-title">{{ $t('argo.resources.others') }}</div>
    <ResourcesTable :rows="others" @open="emit('open', $event)" />
  </div>
</template>

<script lang="ts" setup>
import { computed, defineComponent, h, type PropType } from 'vue'
import { t } from '../../../i18n'

/** Поля приложения, которые читает этот раздел */
interface AppResourceLike {
  namespace?: string
  workloads?: { kind: string; name: string }[] | null
  resources?: { kind: string; name: string; namespace?: string }[] | null
}

/** Workload-ы и прочие ресурсы приложения (Name / Kind / Component, как в Lens) */
const props = defineProps<{ resource: AppResourceLike }>()
const emit = defineEmits<{
  (e: 'open', p: { id: string; ns: string; name: string }): void
}>()

interface Row { kind: string; name: string; component?: string }

const workloads = computed<Row[]>(() => props.resource?.workloads ?? [])
const others = computed<Row[]>(() => props.resource?.resources ?? [])

/** Kind -> id ресурса в приложении; для остальных строка не кликабельна */
const KIND_IDS: Record<string, string> = {
  Deployment: 'deployment', StatefulSet: 'statefulset', DaemonSet: 'daemonset',
  Service: 'service', Ingress: 'ingress', ConfigMap: 'configmap', ServiceAccount: 'serviceaccount',
  PersistentVolumeClaim: 'persistentvolumeclaim', Role: 'role', RoleBinding: 'rolebinding',
}

const ResourcesTable = defineComponent({
  props: {
    rows: { type: Array as PropType<Row[]>, required: true },
    kindsClickable: Boolean,
  },
  emits: ['open'],
  setup(p, { emit: e }) {
    return () => {
      if (!p.rows.length) return h('div', { class: 'rd-empty' }, t('argo.resources.empty'))
      const ns = props.resource?.namespace ?? ''
      return h('div', { class: 'rd-table-wrap' }, h('table', { class: 'rd-table' }, [
        h('thead', h('tr', [t('common.name'), t('defs.columns.kind'), t('defs.props.component')].map(c => h('th', c)))),
        h('tbody', p.rows.map(r => {
          const id = KIND_IDS[r.kind]
          return h('tr', {
            key: `${r.kind}/${r.name}`,
            class: id ? 'rd-click' : '',
            onClick: id ? () => e('open', { id, ns, name: r.name }) : undefined,
          }, [
            h('td', { class: id ? 'rd-link' : '' }, r.name),
            h('td', r.kind),
            h('td', { class: 'rd-muted' }, r.component || '—'),
          ])
        })),
      ]))
    }
  },
})
</script>
