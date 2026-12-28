import { execFileSync } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'

// Only the stopped per-test store is eligible. No user-supplied paths, key,
// HTTP test endpoints or real media are used by this browser drill.
export function prepareBrowserDrill(binary: string, directory: string) {
  const home = mkdtempSync(join(directory, 'gnupg-'))
  const key = join(mkdtempSync(join(directory, 'key-')), 'drill.key')
  const objects = mkdtempSync(join(directory, 'empty-objects-'))
  const workspace = join(mkdtempSync(join(directory, 'restore-')), '.gallerygo')
  mkdirSync(workspace, { mode: 0o700 })
  writeFileSync(key, randomBytes(32).toString('hex'), { flag: 'wx', mode: 0o600 })
  function run(verb: string, ...args: string[]): Record<string, unknown> {
    try {
      const output = execFileSync(binary, ['db', verb, ...args, '--timeout', '15s'], {
        env: { ...process.env, GNUPGHOME: home }, encoding: 'utf8', stdio: 'pipe', timeout: 20_000,
      })
      return JSON.parse(output)
    } catch {
      // Child process errors can include arguments and raw private output.
      throw new Error(`Private browser fixture failed at db ${verb}`)
    }
  }
  const snapshot = run('snapshot', '--database', join(directory, 'homebox.sqlite'), '--confirm', 'DATABASE_ONLY')
  if (typeof snapshot.snapshot_path !== 'string' || snapshot.media_rows !== 0 || snapshot.pending_media_objects !== 0) throw new Error('Expected an inventory-only fixture')
  const archive = run('archive', '--snapshot', snapshot.snapshot_path, '--objects', objects, '--key-file', key, '--confirm', 'ENCRYPT_PRIVATE_DATA')
  if (typeof archive.archive_path !== 'string' || typeof archive.archive_sha256 !== 'string' || archive.stream_round_trip !== true) throw new Error('Missing verified archive')
  const drill = run('prepare-drill', '--archive', archive.archive_path, '--sha256', archive.archive_sha256, '--key-file', key,
    '--scratch', workspace, '--confirm', 'PREPARE_WRITABLE_DRILL')
  if (drill.archive_verified !== true || drill.unencrypted_copy_staged !== true || drill.writable_drill_prepared !== true) throw new Error('Missing verified drill')
  const base = join(workspace, 'recovered'), database = join(base, 'drill', 'homebox.sqlite')
  const check = run('check', '--database', database)
  if (check.integrity !== 'ok' || check.foreign_keys !== true || check.journal_mode !== 'wal') throw new Error('Invalid drill database')
  const checkpoint = join(base, 'homebox.sqlite'), marker = readFileSync(checkpoint + '.sha256')
  function verifyCheckpoint() {
    const media = run('verify-media', '--snapshot', checkpoint, '--objects', join(base, 'objects'))
    if (!marker.equals(readFileSync(checkpoint + '.sha256')) || media.owner_links !== 0 || media.original_references !== 0 || media.thumbnail_references !== 0) {
      throw new Error('Read-only checkpoint changed during the drill')
    }
  }
  verifyCheckpoint()
  return { database, verifyCheckpoint }
}
