<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <CodeBlockSection :title="$t('sections.podAntiAffinity.title')" :lines="lines" />
</template>

<script lang="ts" setup>
import { computed } from 'vue'
import CodeBlockSection from './CodeBlockSection.vue'
import { buildPodAntiAffinityYaml } from '../../../resources/yaml'
import type { k8s } from '../../../../wailsjs/go/models'

const props = defineProps<{ resource: Partial<k8s.DeploymentInfo | k8s.StatefulSetInfo> }>()
const lines = computed(() => buildPodAntiAffinityYaml(props.resource.podAntiAffinity))
</script>
