<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div v-if="subsets.length" class="eps">
    <div v-for="(s, i) in subsets" :key="i" class="eps-subset">
      <div class="rd-row">
        <span class="rd-label">{{ $t('defs.columns.ports') }}</span>
        <span class="rd-value rd-mono">{{ ports(s) }}</span>
      </div>
      <div class="rd-table-wrap">
        <table class="rd-table">
          <thead><tr><th>{{ $t('defs.props.ip') }}</th><th>{{ $t('sections.endpointSubsets.hostname') }}</th><th>{{ $t('defs.columns.node') }}</th><th>{{ $t('defs.columns.target') }}</th><th>{{ $t('sections.endpointSubsets.state') }}</th></tr></thead>
          <tbody>
            <tr v-for="(a, j) in s.addresses" :key="j">
              <td class="rd-mono">{{ a.ip }}</td>
              <td>{{ a.hostname || '—' }}</td>
              <td>
                <a v-if="a.node" class="rd-link" @click="emit('open', { id: 'node', ns: '', name: a.node })">{{ a.node }}</a>
                <template v-else>—</template>
              </td>
              <td>
                <a v-if="a.target" class="rd-link" @click="openRef(a.target)">{{ a.target.kind }}/{{ a.target.name }}</a>
                <template v-else>—</template>
              </td>
              <td><span class="rd-badge" :class="a.ready ? 'rd-ok' : 'rd-warn'">{{ a.ready ? $t('sections.endpointSubsets.ready') : $t('sections.endpointSubsets.notReady') }}</span></td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>
  </div>
  <div v-else class="rd-row"><span class="rd-label">{{ $t('sections.endpointSubsets.subsets') }}</span><span class="rd-muted">—</span></div>
</template>

<script lang="ts" setup>
import { computed } from 'vue'

const props = defineProps<{ resource: Record<string, unknown> }>()
const emit = defineEmits<{ (e: 'open', p: { id: string; ns: string; name: string }): void }>()

interface EndpointSubset { ports?: { name?: string; port: number; protocol?: string }[] }
interface EndpointRef { kind: string; namespace: string; name: string }
const subsets = computed<EndpointSubset[]>(() => (props.resource?.subsets as EndpointSubset[] | undefined) ?? [])
const ports = (s: EndpointSubset) =>
  (s.ports ?? []).map((p) => `${p.name ? p.name + ':' : ''}${p.port}/${p.protocol || 'TCP'}`).join(', ') || '—'
const openRef = (r: EndpointRef) => emit('open', { id: String(r.kind).toLowerCase(), ns: r.namespace, name: r.name })
</script>

<style scoped>
.eps-subset { margin-bottom: 12px; }
</style>