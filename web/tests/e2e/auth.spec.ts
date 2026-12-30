import AxeBuilder from '@axe-core/playwright'
import { test, expect, type Application } from './auth-fixture.ts'
import { runInBootstrapWindow } from './bootstrap-clock.ts'
import { noOverflow, provision, writeContext } from './domain-helpers.ts'
import { messages } from '../../src/lib/messages.ts'

// Credential bodies/cookies must not enter traces, videos, or automatic failure images.
test.use({ trace: 'off', screenshot: 'off', video: 'off' })
const text = messages.auth
const initialPassword = 'browser initial private password'
const newPassword = 'browser replacement private password'
const input = (page: import('@playwright/test').Page, label: string) => page.getByLabel(new RegExp(`^${label}`))

async function setup(page: import('@playwright/test').Page, application: Application) {
  await page.goto('/setup')
  await input(page, text.bootstrap).fill(application.bootstrapToken)
  await input(page, text.username).fill('owner')
  await input(page, text.password).fill(initialPassword)
  await input(page, text.confirmation).fill(initialPassword)
  await runInBootstrapWindow(application.bootstrapExpiresAt, () => page.getByRole('button', { name: text.setup, exact: true }).click())
  await expect(page.getByText(text.setupDone, { exact: true })).toBeVisible()
}

async function login(page: import('@playwright/test').Page, password = initialPassword) {
  await input(page, text.username).fill('owner')
  await input(page, text.password).fill(password)
  await page.getByRole('button', { name: text.login, exact: true }).click()
  await expect(page.getByRole('heading', { name: text.passwordHeading, exact: true })).toBeVisible()
}

async function changePassword(page: import('@playwright/test').Page) {
  await input(page, text.oldPassword).fill(initialPassword)
  await input(page, text.newPassword).fill(newPassword)
  await input(page, text.confirmation).fill(newPassword)
  await page.getByRole('button', { name: text.changePassword, exact: true }).click()
}

test('real setup, mandatory rotation, fresh login and explicit logout', async ({ page, context, application }, info) => {
  const posts: string[] = []
  page.on('request', (request) => { if (request.method() === 'POST') posts.push(new URL(request.url()).pathname) })
  await setup(page, application)
  expect((await context.cookies()).filter((cookie) => cookie.name === 'homebox_session')).toHaveLength(0)
  await login(page)
  await expect(page.getByText(text.mandatory, { exact: true })).toBeVisible()
  await expect(page.getByLabel(messages.connectivityIndicator.label)).toHaveCount(0)
  const cookie = (await context.cookies()).find((cookie) => cookie.name === 'homebox_session')
  expect(cookie?.httpOnly).toBe(true)
  expect(cookie?.sameSite).toBe('Strict')
  expect(await page.evaluate(() => document.cookie.includes('homebox_session'))).toBe(false)
  const forbidden = await page.request.get('/api/v1/items')
  expect(forbidden.status()).toBe(403)
  expect((await forbidden.json()).error.code).toBe('PASSWORD_CHANGE_REQUIRED')
  await changePassword(page)
  await expect(page.getByText(text.passwordDone, { exact: true })).toBeVisible()
  expect((await context.cookies()).filter((cookie) => cookie.name === 'homebox_session')).toHaveLength(0)
  await login(page, newPassword)
  await expect(page.getByText(text.mandatory, { exact: true })).toHaveCount(0)
  await expect(page.getByLabel(messages.connectivityIndicator.label).getByText(messages.connectivityIndicator.phases.reachable)).toBeVisible()
  for (const colorScheme of ['light', 'dark'] as const) {
    await page.emulateMedia({ colorScheme })
    await expect(page.locator('html')).toHaveAttribute('data-theme', colorScheme)
    expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations).toEqual([])
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    for (const button of await page.getByRole('button').all()) {
      const box = await button.boundingBox()
      expect(box?.height).toBeGreaterThanOrEqual(44)
      expect(box?.width).toBeGreaterThanOrEqual(44)
    }
    // All credential fields are empty at this point; no token/password image is captured.
    await page.screenshot({ path: info.outputPath(`account-${colorScheme}.png`), fullPage: true })
  }
  await page.getByRole('button', { name: text.logout, exact: true }).click()
  const dialog = page.getByRole('alertdialog')
  await expect(dialog.getByRole('button', { name: text.cancel, exact: true })).toBeFocused()
  expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze()).violations).toEqual([])
  await dialog.getByRole('button', { name: text.cancel, exact: true }).click()
  expect(posts.filter((path) => path.endsWith('/logout'))).toHaveLength(0)
  await page.getByRole('button', { name: text.logout, exact: true }).click()
  await dialog.getByRole('button', { name: text.logout, exact: true }).click()
  await expect(page.getByText(text.logoutDone, { exact: true })).toBeVisible()
  await expect(page.getByLabel(messages.connectivityIndicator.label)).toHaveCount(0)
  expect(posts).toEqual(['/api/v1/auth/setup', '/api/v1/auth/login', '/api/v1/auth/password', '/api/v1/auth/login', '/api/v1/auth/logout'])
  expect((await context.cookies()).filter((cookie) => cookie.name === 'homebox_session')).toHaveLength(0)
})

test('offline owner recovery requires rotation before reopening unchanged Stock', async ({ page, application }) => {
  await provision(page, application)
  const create = async (path: string, data: object, revision?: number) => {
    const response = await page.request.post(`/api/v1/${path}`, { headers: await writeContext(page, application.url, revision), data })
    expect(response.status()).toBe(200)
    return response.json()
  }
  const room = await create('locations', { name: '儲藏室', code: 'ROOM' })
  const item = await create('items', { name: '小麥粉', tracking_mode: 'quantity', unit_code: 'kg', base_unit: 'g', scale_factor: 1000 })
  await create('stock/receive', { item_id: item.id, target_location_id: room.id, quantity_base: 750 }, item.revision)
  const inventory = `/api/v1/inventory?item_id=${item.id}`
  const route = `/items/${item.id}/holdings`
  const before = await page.request.get(inventory)
  expect(before.status()).toBe(200)
  const stock = await before.json()
  expect(stock.data).toHaveLength(1)
  expect(stock.data[0]).toMatchObject({ item_id: item.id, location_id: room.id, quantity_base: 750, revision: 1 })

  // Keep the original browser cookie. Only the offline operation revokes access.
  const temporary = await application.restartAfterOwnerReset()
  expect((await page.request.get(inventory)).status()).toBe(401)
  const posts: string[] = []
  page.on('request', request => { if (request.method() === 'POST') posts.push(new URL(request.url()).pathname) })
  await page.goto(route)
  await expect(page).toHaveURL(`${application.url}/login`)
  await expect(page.getByText(text.recoveryHelp)).toBeVisible()
  await login(page, temporary)
  await expect(page.getByText(text.mandatory, { exact: true })).toBeVisible()
  await expect(page.getByText('750 "g"', { exact: true })).toHaveCount(0)
  const denied = await page.request.get(inventory)
  expect(denied.status()).toBe(403)
  expect((await denied.json()).error.code).toBe('PASSWORD_CHANGE_REQUIRED')

  const replacement = crypto.randomUUID()
  await input(page, text.oldPassword).fill(temporary)
  await input(page, text.newPassword).fill(replacement)
  await input(page, text.confirmation).fill(replacement)
  await page.getByRole('button', { name: text.changePassword, exact: true }).click()
  await expect(page.getByText(text.passwordDone, { exact: true })).toBeVisible()
  expect((await page.request.get(inventory)).status()).toBe(401)
  await input(page, text.username).fill('owner')
  await input(page, text.password).fill(replacement)
  await page.getByRole('button', { name: text.login, exact: true }).click()
  await expect(page).toHaveURL(application.url + route)
  const row = page.getByRole('listitem').filter({ has: page.getByRole('heading', { name: '"儲藏室"', exact: true }) })
  await expect(row.getByText('750 "g"', { exact: true })).toBeVisible()
  await noOverflow(page)
  expect(posts).toEqual(['/api/v1/auth/login', '/api/v1/auth/password', '/api/v1/auth/login'])
  await page.goto('about:blank')
  await application.restart()
  const after = await page.request.get(inventory)
  expect(after.status()).toBe(200)
  expect(await after.json()).toEqual(stock)
})

test('warns beside logout after a throttled attempt and requires fresh confirmation', async ({ page, application }) => {
  await provision(page, application)
  await page.goto('/settings/account')
  const logout = page.getByRole('button', { name: text.logout, exact: true })
  const dialog = page.getByRole('alertdialog')
  let attempts = 0
  // Only the first refusal is simulated. The retry must revoke the real session.
  await page.route('**/api/v1/auth/logout', route => {
    attempts++
    if (attempts === 1) return route.fulfill({ status: 429, contentType: 'application/json',
      headers: { 'Retry-After': '1' }, body: JSON.stringify({ error: { code: 'RATE_LIMITED' } }) })
    return route.continue()
  })
  await logout.click()
  await dialog.getByRole('button', { name: text.logout, exact: true }).click()
  const warning = page.getByRole('alert').filter({ hasText: text.logoutFailed })
  await expect(warning).toContainText(text.logoutFailedHelp)
  await expect(warning).toContainText(`${text.seconds}1`)
  await expect(warning).toBeInViewport()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await expect(page.locator('form').getByText(text.logoutFailed)).toHaveCount(0)
  await expect(page.getByText(text.logoutDone)).toHaveCount(0)
  await expect(page).toHaveURL(`${application.url}/settings/account`)
  expect((await page.request.get('/api/v1/auth/me')).status()).toBe(200)
  await logout.click()
  await dialog.getByRole('button', { name: text.cancel, exact: true }).click()
  await expect(warning).toBeVisible()
  await expect(page.getByRole('button', { name: text.logout, exact: true })).toBeEnabled()
  await new Promise(resolve => setTimeout(resolve, 1100))
  expect(attempts).toBe(1)
  await logout.click()
  await dialog.getByRole('button', { name: text.logout, exact: true }).click()
  await expect(page.getByText(text.logoutDone)).toBeVisible()
  await expect(warning).toHaveCount(0)
  expect(attempts).toBe(2)
  expect((await page.request.get('/api/v1/auth/me')).status()).toBe(401)
})

test('dirty navigation, keyboard validation and offline reconnect never replay credentials', async ({ page, context }) => {
  const posts: string[] = []
  page.on('request', (request) => { if (request.method() === 'POST') posts.push(request.url()) })
  await page.goto('/')
  await page.getByRole('link', { name: messages.app.account, exact: true }).click()
  await page.getByRole('button', { name: text.login, exact: true }).click()
  await expect(page.getByText(text.usernameBounds, { exact: true })).toBeVisible()
  await expect(input(page, text.username)).toBeFocused()
  await input(page, text.username).fill('owner')
  await page.evaluate(() => history.back())
  await expect(page.getByRole('alertdialog').getByRole('button', { name: text.stay, exact: true })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(page).toHaveURL(/\/login$/)
  await expect(input(page, text.username)).toHaveValue('owner')
  await page.getByRole('link', { name: text.firstTime, exact: true }).click()
  let dialog = page.getByRole('alertdialog')
  await expect(dialog.getByRole('button', { name: text.stay, exact: true })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(page).toHaveURL(/\/login$/)
  await expect(input(page, text.username)).toHaveValue('owner')
  await context.setOffline(true)
  await expect(page.getByText(text.offline, { exact: true })).toBeVisible()
  await context.setOffline(false)
  await expect(input(page, text.username)).toHaveValue('')
  expect(posts).toEqual([])
  await input(page, text.password).fill('not submitted private text')
  await page.getByRole('link', { name: text.firstTime, exact: true }).click()
  dialog = page.getByRole('alertdialog')
  await dialog.getByRole('button', { name: text.leave, exact: true }).click()
  await expect(input(page, text.bootstrap)).toHaveValue('')
  await expect(input(page, text.password)).toHaveValue('')
  expect(posts).toEqual([])
})

test('a committed password change with a malformed reply is uncertain, not replayed', async ({ page, application }) => {
  await setup(page, application)
  await login(page)
  let writes = 0
  await page.route('**/api/v1/auth/password', async (route) => {
    writes++
    const response = await route.fetch()
    expect(response.status()).toBe(200)
    await route.fulfill({ response, body: '<html>incomplete proxy reply</html>', headers: { ...response.headers(), 'content-type': 'text/html' } })
  })
  await changePassword(page)
  await expect(page.getByText(text.uncertain, { exact: true })).toBeVisible()
  await expect(page.getByText(text.passwordDone, { exact: true })).toHaveCount(0)
  expect(writes).toBe(1)
  await page.unroute('**/api/v1/auth/password')
  await login(page, newPassword)
  expect(writes).toBe(1)
  await expect(page.getByText(text.mandatory, { exact: true })).toHaveCount(0)
})

test('recovers a failed lazy account chunk explicitly and supports 200 percent text', async ({ page }) => {
  await page.goto('/')
  await page.route('**/assets/account-page-*.js', (route) => route.abort('failed'))
  await page.getByRole('link', { name: messages.app.account, exact: true }).click()
  await expect(page.getByRole('heading', { name: messages.app.loadError })).toBeVisible()
  await page.unroute('**/assets/account-page-*.js')
  await page.getByRole('button', { name: messages.app.reload, exact: true }).click()
  await expect(page.getByRole('heading', { name: text.loginHeading, exact: true })).toBeVisible()
  await page.evaluate(() => { document.documentElement.style.fontSize = '200%' })
  await expect(input(page, text.username)).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.getByRole('link', { name: text.firstTime, exact: true }).click()
  await expect(input(page, text.bootstrap)).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.getByRole('button', { name: messages.theme.label, exact: true }).click()
  const menu = page.getByRole('menu')
  await expect(menu).toBeVisible()
  const box = await menu.boundingBox()
  expect(box?.x).toBeGreaterThanOrEqual(0)
  expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(page.viewportSize()?.width ?? 0)
  await page.keyboard.press('Escape')
  await expect(menu).toHaveCount(0)
  expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze()).violations).toEqual([])
})
