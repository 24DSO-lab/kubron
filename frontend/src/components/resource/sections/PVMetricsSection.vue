<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <MetricsBlock v-if="clusterName && resource.status === 'Bound' && resource.claimName">
    <PvcMetricsViewer
      :cluster-name="clusterName"
      :namespace="resource.claimNamespace ?? ''"
      :claim="resource.claimName ?? ''"
    />
  </MetricsBlock>
</template>

<script lang="ts" setup>
import { inject, ref } from 'vue'
import MetricsBlock from './MetricsBlock.vue'
import PvcMetricsViewer from '../../metrics/PvcMetricsViewer.vue'
import { clusterNameKey } from '../../../resources/context'
import type { k8s } from '../../../../wailsjs/go/models'

defineProps<{ resource: Partial<k8s.PVInfo> }>()
const clusterName = inject(clusterNameKey, ref(undefined))
</script>