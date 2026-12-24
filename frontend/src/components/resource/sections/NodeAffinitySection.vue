<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <CodeBlockSection :title="$t('sections.nodeAffinity.title')" :lines="lines" />
</template>

<script lang="ts" setup>
import { computed } from 'vue'
import CodeBlockSection from './CodeBlockSection.vue'
import { buildNodeAffinityYaml } from '../../../resources/yaml'
import type { k8s } from '../../../../wailsjs/go/models'

const props = defineProps<{ resource: Partial<k8s.DaemonSetInfo | k8s.StatefulSetInfo> }>()
const lines = computed(() => buildNodeAffinityYaml(props.resource.affinity))
</script>
