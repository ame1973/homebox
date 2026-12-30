import { basename } from 'node:path'

// Report only runner status and static source coordinates. Test titles, error
// objects, attachments and worker output can contain private fixture values.
export default class CIReporter {
  counts = { passed: 0, failed: 0, timedOut: 0, interrupted: 0, skipped: 0 }

  printsToStdio() { return true }

  onTestEnd(test, result) {
    this.counts[result.status]++
    if (result.status === test.expectedStatus || result.status === 'skipped') return
    const file = basename(test.location.file)
    const source = /^[a-z0-9-]+\.spec\.ts$/.test(file) ? file : 'spec'
    console.log(`Unexpected browser result: ${source}:${test.location.line} (${result.status})`)
  }

  onError() {
    console.log('Browser runner error; reproduce locally for private diagnostics.')
  }

  onEnd(result) {
    console.log(`Browser run: ${result.status}; attempts: ${JSON.stringify(this.counts)}`)
  }
}
