<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div v-if="policies.length" class="rd-table-wrap">
    <table class="rd-table">
      <thead><tr><th>{{ $t('common.name') }}</th><th>{{ $t('defs.columns.policyTypes') }}</th></tr></thead>
      <tbody>
        <tr
          v-for="p in policies"
          :key="`${p.namespace}/${p.name}`"
          class="rd-click"
          @click="emit('open', { id: 'networkpolicy', ns: p.namespace, name: p.name })"
        >
          <td class="rd-link">{{ p.name }}</td>
          <td>{{ (p.policyTypes ?? []).join(', ') || '—' }}</td>
        </tr>
      </tbody>
    </table>
  </div>
  <div v-else class="rd-empty">{{ $t('sections.serviceNetworkPolicies.empty') }}</div>
</template>

<script lang="ts" setup>
import { computed } from 'vue'
import type { k8s } from '../../../../wailsjs/go/models'

const props = defineProps<{ resource: Partial<k8s.ServiceDetail> }>()
const emit = defineEmits<{
  (e: 'open', p: { id: string; ns: string; name: string; item?: k8s.ServiceNetworkPolicy }): void
}>()
const policies = computed<k8s.ServiceNetworkPolicy[]>(() => props.resource.networkPolicies ?? [])
</script>