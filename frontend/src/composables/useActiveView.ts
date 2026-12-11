// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { ref } from 'vue'

/*
 * Активный view приложения: id из resources/registry (ресурс или экран). Состояние общее на приложение.
 * Какой компонент рисует view, решает реестр (resolveView), см. components/ActiveView.vue.
 */
const currentView = ref('overview')

function switchView(view: string) {
  currentView.value = view
}

export function useActiveView() {
  return { currentView, switchView }
}
