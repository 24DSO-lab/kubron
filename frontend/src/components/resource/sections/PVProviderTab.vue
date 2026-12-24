<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div v-if="provider" class="pv-tab">
    <div class="rd-row pv-row">
      <span class="rd-label">{{ $t('sections.pvProvider.sourceProvider') }}</span>
      <span class="rd-value">{{ provider.source }}</span>
    </div>
    <div v-for="f in provider.fields" :key="f.name" class="rd-row pv-row">
      <span class="rd-label" :title="f.name">{{ f.name }}</span>
      <span class="rd-value">{{ f.value }}</span>
    </div>
  </div>
  <div v-else class="rd-empty">{{ $t('sections.pvProvider.empty') }}</div>
</template>

<script lang="ts" setup>
import { computed } from 'vue'
import type { k8s } from '../../../../wailsjs/go/models'

const props = defineProps<{ resource: Partial<k8s.PVInfo> }>()
const provider = computed<k8s.PVProviderInfo | null>(() => props.resource.provider ?? null)
</script>

<style scoped>
.pv-tab { padding: 4px 0; }
/* длинные ключи (storage.kubernetes.io/csiProvisionerIdentity) не обрезаем */
.pv-row { grid-template-columns: minmax(150px, 40%) 1fr; }
.pv-row .rd-label { white-space: normal; overflow: visible; word-break: break-all; }
</style>