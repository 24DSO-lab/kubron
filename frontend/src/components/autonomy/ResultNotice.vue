<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <p v-if="error" class="notice notice-bad" role="alert">{{ error }}</p>
  <p v-else-if="result && result !== 'ok'" class="notice" :class="`notice-${toneOf(result)}`" role="alert"
    :data-testid="`server-result-${result}`">{{ $t(messageKey(result)) }}</p>
  <p v-if="stale" class="notice notice-warn">{{ $t('remoteServer.stale') }}</p>
  <p v-if="loadedAt && !stale" class="hint">{{ $t('remoteServer.loadedAt', { time: formatTime(loadedAt) }) }}</p>
</template>

<script lang="ts" setup>
import { formatTime } from '../../i18n/format'
import type { ServerResult } from '../../platform/remoteServer'
import { messageKey, toneOf } from './outcome'

defineProps<{ result?: ServerResult; error: string; stale: boolean; loadedAt: number }>()
</script>

<style src="./autonomy.css" scoped></style>
