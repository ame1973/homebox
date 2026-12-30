import { test as base } from '@playwright/test'
import { execFileSync, spawn } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { cleanupPrivateApplication, stopPrivateServer } from './private-application.ts'
import { waitForBootstrapWindow } from './bootstrap-clock.ts'

export type Application = {
  url: string; restart: () => Promise<void>; restartFromArchive: () => Promise<() => void>
  restartAfterOwnerReset: () => Promise<string>
  bootstrapToken: string; readonly database: string; bootstrapExpiresAt: string; bootstrapFixtureCheckedAt: number
}

// Private per-test stores avoid sharing a setup token/account/rate window across
// viewports or bypassing the production limiter with a test-only HTTP endpoint.
export const test = base.extend<{ application: Application; mediaUploads: boolean; applicationDatabaseFixture: { prepare: (database: string) => void; privateMedia?: boolean } | undefined }, { homeboxBinary: string; applicationWebDirectory: string }>({
  applicationDatabaseFixture: [undefined, { option: true }],
  mediaUploads: [false, { option: true }],
  applicationWebDirectory: [fileURLToPath(new URL('../../dist', import.meta.url)), { scope: 'worker' }],
  homeboxBinary: [async ({ browserName }, provideFixture) => {
    const directory = mkdtempSync(join(tmpdir(), `homebox-auth-${browserName}-binary-`))
    const binary = join(directory, 'homebox')
    try {
      execFileSync('go', ['-C', fileURLToPath(new URL('../../../server', import.meta.url)), 'build', '-mod=readonly', '-trimpath', '-o', binary, './cmd/homebox'], { env: { ...process.env, CGO_ENABLED: '0' }, stdio: 'pipe' })
      await provideFixture(binary)
    } finally { rmSync(directory, { recursive: true, force: true }) }
  }, { scope: 'worker' }],
  application: async ({ homeboxBinary, applicationWebDirectory, applicationDatabaseFixture, mediaUploads }, provideFixture) => {
    const directory = mkdtempSync(join(tmpdir(), 'homebox-auth-browser-'))
    const source = applicationDatabaseFixture?.privateMedia ? join(directory, 'private-data') : directory
    const original = join(source, 'homebox.sqlite')
    let database = original
    const tokenFile = join(directory, 'bootstrap.token')
    let child: ReturnType<typeof spawn> | undefined
    let failure: { error: unknown } | undefined
    try {
      if (source !== directory) mkdirSync(source, { mode: 0o700 })
      execFileSync(homeboxBinary, ['db', 'migrate', '--database', database], { stdio: 'pipe' })
      if (applicationDatabaseFixture) {
        // Offline legacy data setup only: no server is running, and the callback
        // must close its connection before the real CLI/server opens this file.
        applicationDatabaseFixture.prepare(database)
        execFileSync(homeboxBinary, ['db', 'check', '--database', database], { stdio: 'pipe' })
      }
      const delivery = execFileSync(homeboxBinary, ['auth', 'bootstrap', '--database', database, '--output', tokenFile], { stdio: 'pipe', encoding: 'utf8' })
      let metadata: unknown
      try { metadata = JSON.parse(delivery) } catch { throw new Error('Invalid private bootstrap metadata') }
      const expires = typeof metadata === 'object' && metadata !== null && 'expires_at' in metadata ? metadata.expires_at : undefined
      if (typeof expires !== 'string') throw new Error('Invalid private bootstrap metadata')
      function start(port: string) {
        const server = spawn(homeboxBinary, ['serve', '--listen', `127.0.0.1:${port}`, '--database', database, '--web-dir', applicationWebDirectory], {
          stdio: ['ignore', 'pipe', 'pipe'], env: { ...process.env, HOMEBOX_MEDIA_UPLOADS: String(mediaUploads) },
        })
        child = server
        server.stderr.resume()
        return new Promise<{ public_origin: string }>((resolve, reject) => {
          let output = ''
          const timeout = setTimeout(() => reject(new Error('Private auth server startup timed out')), 10_000)
          server.once('error', (error) => { clearTimeout(timeout); reject(error) })
          server.once('exit', () => { clearTimeout(timeout); reject(new Error('Private auth server exited before startup')) })
          server.stdout.on('data', (data: Buffer) => {
            output += data.toString()
            if (output.includes('\n')) {
              clearTimeout(timeout)
              try { resolve(JSON.parse(output.split('\n')[0] ?? '')) } catch (error) { reject(error) }
            }
          })
        })
      }
      const ready = await start('0')
      async function relaunch() {
        const next = await start(new URL(ready.public_origin).port)
        if (next.public_origin !== ready.public_origin) throw new Error('Private server origin changed on restart')
      }
      async function restart() {
        await stopPrivateServer(child)
        await relaunch()
      }
      async function restartAfterOwnerReset() {
        if (database !== original || applicationDatabaseFixture) throw new Error('Expected a fresh private fixture')
        await stopPrivateServer(child)
        const output = join(directory, 'owner-reset.txt')
        // Only the disposable store and a private delivery file are passed to the CLI.
        // Suppress command output and keep the temporary password out of diagnostics.
        let temporary: string
        try {
          execFileSync(homeboxBinary, ['auth', 'reset-password', '--database', original, '--output', output,
            '--confirm', 'RESET_PASSWORD'], { stdio: 'ignore', timeout: 15_000 })
          temporary = readFileSync(output, 'utf8').trim()
          rmSync(output)
        } catch { throw new Error('Private offline owner recovery failed') }
        await relaunch()
        return temporary
      }
      async function restartFromArchive() {
        if (database !== original || process.env.HOMEBOX_TEST_ARCHIVE_CLI !== '1') throw new Error('Recovery fixture not available')
        const { prepareBrowserDrill } = await import('./recovery-drill.ts')
        await stopPrivateServer(child)
        const drill = prepareBrowserDrill(homeboxBinary, directory, applicationDatabaseFixture?.privateMedia === true)
        database = drill.database
        await relaunch()
        return drill.verifyCheckpoint
      }
      if (await waitForBootstrapWindow(expires)) console.warn('Private bootstrap clock was before issuance; waited before the first setup request')
      const bootstrapFixtureCheckedAt = Date.now()
      await provideFixture({ url: ready.public_origin, restart, restartFromArchive, restartAfterOwnerReset, bootstrapToken: readFileSync(tokenFile, 'utf8').trim(), get database() { return database }, bootstrapExpiresAt: expires, bootstrapFixtureCheckedAt })
    } catch (error) {
      failure = { error }
      throw error
    } finally {
      await cleanupPrivateApplication(child, directory, failure)
    }
  },
  baseURL: async ({ application }, provideFixture) => { await provideFixture(application.url) },
})

export { expect } from '@playwright/test'
