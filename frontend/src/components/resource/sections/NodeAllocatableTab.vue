<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <NodeResourcesTable :title="$t('defs.tabs.allocatable')" :fields="resource?.allocatable ?? []" />
</template>

<script lang="ts" setup>
import NodeResourcesTable from './NodeResourcesTable.vue'
import type { k8s } from '../../../../wailsjs/go/models'

defineProps<{ resource: Partial<k8s.NodeDetail> }>()
</script>
