// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from '@playwright/test'

const ssoStatus = (localLoginDisabled: boolean, needsSetup = false) => ({
  needsSetup,
  user: null,
  idleTimeoutMinutes: 15,
  sso: {
    enabled: true,
    label: '',
    loginUrl: '/auth/sso/login',
    localLoginDisabled,
  },
})

test('SSO-only login shows the provider button, localized error, and removes the error query', async ({ page }) => {
  await page.route('**/api/rpc/AuthStatus', route => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ result: ssoStatus(true) }),
  }))

  await page.goto('/?sso_error=expired&keep=1')
  await expect(page.getByRole('heading', { name: 'Вход', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Войти через SSO' })).toBeVisible()
  await expect(page.locator('input[autocomplete=current-password]')).toHaveCount(0)
  await expect(page.getByRole('alert')).toBeVisible()
  await expect(page).toHaveURL(/keep=1/)
  await expect(page).not.toHaveURL(/sso_error/)

  await page.route('**/auth/sso/login', route => route.fulfill({
    status: 200,
    contentType: 'text/plain',
    body: 'SSO route reached',
  }))
  await page.getByRole('button', { name: 'Войти через SSO' }).click()
  await expect(page).toHaveURL(/\\/auth\\/sso\\/login$/)
  await expect(page.getByText('SSO route reached')).toBeVisible()
})

test('SSO can coexist with local password login; first setup does not show SSO', async ({ page }) => {
  await page.route('**/api/rpc/AuthStatus', route => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ result: ssoStatus(false) }),
  }))
  await page.goto('/')
  await expect(page.getByRole('button', { name: 'Войти через SSO' })).toBeVisible()
  await expect(page.locator('input[autocomplete=current-password]')).toBeVisible()
  await expect(page.getByText('или', { exact: true })).toBeVisible()

  await page.unroute('**/api/rpc/AuthStatus')
  await page.route('**/api/rpc/AuthStatus', route => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ result: ssoStatus(false, true) }),
  }))
  await page.reload()
  await expect(page.getByRole('heading', { name: 'Добро пожаловать в Kubron', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Войти через SSO' })).toHaveCount(0)
})
