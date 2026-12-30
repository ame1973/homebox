import { execFileSync } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { constants, copyFileSync, mkdirSync, mkdtempSync, readFileSync, renameSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'

// Only the stopped per-test store is eligible. No user-supplied paths, key,
// HTTP test endpoints or real media are used by this browser drill.
export function prepareBrowserDrill(binary: string, directory: string, privateMedia: boolean) {
  const source = privateMedia ? join(directory, 'private-data') : directory
  const home = mkdtempSync(join(directory, 'gnupg-'))
  const key = join(mkdtempSync(join(directory, 'key-')), 'drill.key')
  const objects = privateMedia ? join(source, 'homebox.sqlite.media', 'objects') : mkdtempSync(join(directory, 'empty-objects-'))
  const expectedMedia = (report: Record<string, unknown>) => report.original_references === (privateMedia ? 1 : 0) &&
    report.owner_links === (privateMedia ? 3 : 0) && report.thumbnail_references === 0
  const workspace = join(mkdtempSync(join(directory, 'restore-')), '.homebox-recovery')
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
  const snapshot = run('snapshot', '--database', join(source, 'homebox.sqlite'), '--confirm', 'DATABASE_ONLY')
  if (typeof snapshot.snapshot_path !== 'string' || snapshot.media_rows !== (privateMedia ? 1 : 0) || snapshot.pending_media_objects !== 0) throw new Error('Unexpected recovery fixture')
  const archive = run('archive', '--snapshot', snapshot.snapshot_path, '--objects', objects, '--key-file', key, '--confirm', 'ENCRYPT_PRIVATE_DATA')
  if (typeof archive.archive_path !== 'string' || typeof archive.archive_sha256 !== 'string' || archive.stream_round_trip !== true) throw new Error('Missing verified archive')
  let returned = archive.archive_path
  if (privateMedia) {
    // Only move the stopped, disposable fixture. Its original database and
    // object paths must be absent before reading the local ciphertext copy.
    returned = join(mkdtempSync(join(directory, 'copy-')), 'returned.tar.gpg')
    copyFileSync(archive.archive_path, returned, constants.COPYFILE_EXCL)
    renameSync(source, join(mkdtempSync(join(directory, 'offline-')), 'private-data'))
  }
  const drill = run('prepare-drill', '--archive', returned, '--sha256', archive.archive_sha256, '--key-file', key,
    '--scratch', workspace, '--confirm', 'PREPARE_WRITABLE_DRILL')
  if (drill.archive_verified !== true || drill.unencrypted_copy_staged !== true || drill.writable_drill_prepared !== true || !expectedMedia(drill)) throw new Error('Missing verified drill')
  const base = join(workspace, 'recovered'), database = join(base, 'drill', 'homebox.sqlite')
  const check = run('check', '--database', database)
  if (check.integrity !== 'ok' || check.foreign_keys !== true || check.journal_mode !== 'wal') throw new Error('Invalid drill database')
  const checkpoint = join(base, 'homebox.sqlite'), marker = readFileSync(checkpoint + '.sha256')
  function verifyCheckpoint() {
    const media = run('verify-media', '--snapshot', checkpoint, '--objects', join(base, 'objects'))
    if (!marker.equals(readFileSync(checkpoint + '.sha256')) || !expectedMedia(media)) {
      throw new Error('Read-only checkpoint changed during the drill')
    }
  }
  verifyCheckpoint()
  return { database, verifyCheckpoint }
}
