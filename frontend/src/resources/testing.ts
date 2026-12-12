// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import type { ActionContext } from './types'

/**
 * Контекст действий для тестов: задаём только методы, которые вызывает проверяемое действие.
 * Остальные методы действие не трогает, поэтому Partial -> ActionContext здесь безопасен.
 */
export const fakeCtx = (methods: Partial<ActionContext>): ActionContext => methods as ActionContext
