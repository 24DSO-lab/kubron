<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <MetricsBlock v-if="clusterName && nodeName">
    <NodeMetricsViewer :cluster-name="clusterName" :node-name="nodeName" />
  </MetricsBlock>
</template>

<script lang="ts" setup>
import { computed, inject, ref } from 'vue'
import MetricsBlock from './MetricsBlock.vue'
import NodeMetricsViewer from '../../metrics/NodeMetricsViewer.vue'
import { clusterNameKey } from '../../../resources/context'
import type { k8s } from '../../../../wailsjs/go/models'

const props = defineProps<{ resource: Partial<k8s.NodeDetail> }>()

const clusterName = inject(clusterNameKey, ref(undefined))
const nodeName = computed(() => props.resource?.name || '')
</script>
