// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0
import { expect, test } from '@playwright/test'

// The smoke suite creates the administrator. The browser exercises the Web
// transport with controlled responses; server authorization has separate tests.
test('parent observation displays partial outcomes and clears data after network loss', async ({ page }) => {
  const owner = { kind: 'organization', organizationId: 'org-1' }
  await page.route('**/api/parents?*', route => route.fulfill({
    json: { items: [{ parentId: 'parent-a', owner, state: 'partially_succeeded' }] },
  }))
  await page.route('**/api/parents/parent-a/children?*', route => route.fulfill({
    json: { items: [
      { slotId: 'slot-a', clusterId: 'cluster-a', wave: 1, owner, state: 'succeeded' },
      { slotId: 'slot-b', clusterId: 'cluster-b', wave: 2, owner, state: 'unknown' },
    ] },
  }))
  await page.goto('/')
  await page.locator('input[autocomplete=username]').fill('e2e-admin')
  await page.locator('input[autocomplete=current-password]').fill('e2e-password-1')
  await page.getByRole('button', { name: 'Войти' }).click()
  await page.getByRole('button', { name: 'Родительские и дочерние запуски' }).first().click()
  const panel = page.getByRole('region', { name: 'Родительские и дочерние запуски' })
  await expect(panel).toContainText('Частично успешно')
  await panel.getByRole('button', { name: 'Дочерние запуски' }).click()
  await expect(panel).toContainText('cluster-b')
  await expect(panel).toContainText('Неизвестно')
  await page.route('**/api/parents?*', route => route.abort())
  await panel.getByRole('button', { name: 'Обновить' }).click()
  await expect(panel.getByRole('alert')).toBeVisible()
  await expect(panel).not.toContainText('cluster-b')
  await expect(panel).not.toContainText('parent-a')
})
