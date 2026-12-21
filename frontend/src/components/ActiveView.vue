<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <!-- Ресурс каркаса: список рисует ResourceList; ключ пересоздаёт его при смене кластера и view -->
  <ResourceList v-if="resolved?.kind === 'resource'" :key="`${clusterName}/${resolved.def.view}`"
    :def="resolved.def" />

  <!-- Самостоятельный экран: сменился компонент — старый размонтируется, ленивый новый загружается.
       Экран с clusterScoped привязан к кластеру: ключ пересоздаёт его при смене кластера, иначе остаются
       данные, подписки и таймеры прежнего (как у ResourceList выше). Остальные экраны смена кластера не трогает -->
  <component :is="resolved.screen.component" v-else-if="resolved?.kind === 'screen'"
    :key="resolved.screen.clusterScoped ? clusterName : undefined"
    v-bind="screenProps(resolved.screen, clusterName)" v-on="screenEvents" />
</template>

<script lang="ts" setup>
import { computed, watch } from 'vue'
import ResourceList from './resource/ResourceList.vue'
import { resolveView, screenProps } from '../resources/registry'

/*
 * Единственное место, где view превращается в компонент: выбор делает реестр (resolveView),
 * здесь только отображение. Состояние (какой view активен) и навигацию держит вызывающий.
 */
const props = defineProps<{
  /** Активный view (currentView) */
  view: string
  /** Активный кластер; пустая строка — кластера нет (разделы управления) */
  clusterName: string
}>()

const emit = defineEmits<{ (e: 'navigate', view: string): void }>()

const resolved = computed(() => resolveView(props.view))

// Неизвестный view ничего не рисует; в dev сообщаем, чтобы забытая регистрация не прошла молча
watch(resolved, r => {
  if (!r && import.meta.env.DEV) console.warn(`unknown view '${props.view}': not registered in resources/registry`)
}, { immediate: true })

const forwardNavigate = (view: string) => emit('navigate', view)

const screenEvents = computed(() => {
  const r = resolved.value
  return r?.kind === 'screen' && r.screen.navigates ? { navigate: forwardNavigate } : {}
})
</script>
