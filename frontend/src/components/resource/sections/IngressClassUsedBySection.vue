<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div class="rd-row">
    <span class="rd-label">{{ $t('defs.columns.usedBy') }}</span>
    <span v-if="!list.length" class="rd-muted">—</span>
    <span v-else class="rd-value rd-links">
      <a
        v-for="u in list"
        :key="`${u.namespace}/${u.name}`"
        class="rd-link"
        @click="emit('open', { id: 'ingress', ns: u.namespace, name: u.name })"
      >{{ u.namespace }}/{{ u.name }}<span v-if="u.implicit" class="rd-muted"> {{ $t('sections.ingressClassUsedBy.implicit') }}</span></a>
    </span>
  </div>
</template>

<script lang="ts" setup>
import { computed } from 'vue'

const props = defineProps<{ resource: Record<string, unknown> }>()
const emit = defineEmits<{ (e: 'open', p: { id: string; ns: string; name: string }): void }>()
interface UsedByItem { namespace: string; name: string; kind: string }
const list = computed<UsedByItem[]>(() => (props.resource?.usedBy as UsedByItem[] | undefined) ?? [])
</script>