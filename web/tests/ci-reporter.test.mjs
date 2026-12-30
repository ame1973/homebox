import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

const web = fileURLToPath(new URL('../', import.meta.url))

test('CI reports a failed browser test without disclosing the diagnostic payload', t => {
  // Keep the runner and its output isolated from the application and normal reports.
  const dir = mkdtempSync(join(web, '.reporter-test-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const config = join(dir, 'playwright.config.mjs')
  writeFileSync(config, 'export default { workers: 1, retries: 0 }')
  writeFileSync(join(dir, 'sample.spec.ts'), `import { test } from '@playwright/test'
test('private-marker-title', async ({}, info) => {
  console.log('private-marker-stdout')
  console.error('private-marker-stderr')
  await info.attach('private-marker-attachment', { body: 'private-marker-body' })
  throw new Error('private-marker-error')
})
test('success', () => {})
test.skip('not run', () => {})
`)
  const result = spawnSync(process.execPath, ['node_modules/@playwright/test/cli.js', 'test', '--config', config,
    '--reporter=./scripts/ci-reporter.mjs'], { cwd: web, encoding: 'utf8', timeout: 30_000 })
  assert.ifError(result.error)
  assert.equal(result.status, 1)
  const output = result.stdout + result.stderr
  assert.doesNotMatch(output, /private-marker/)
  assert.match(output, /Unexpected browser result: sample\.spec\.ts:2 \(failed\)/)
  assert.match(output, /Browser run: failed; attempts: .*"passed":1,"failed":1,.*"skipped":1/)
})
