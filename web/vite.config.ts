import { lstatSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath, URL } from 'node:url'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { defineConfig } from 'vite'

// The worker manifest only limits caching. Check the entire public input
// before Vite can copy additional files into the shipped frontend.
const publicTree = new Map([
  ['', ['favicon.svg', 'manifest.webmanifest', 'icons', 'licenses']],
  ['icons', ['homebox.svg', 'homebox-180.png', 'homebox-192.png', 'homebox-512.png']],
  ['licenses', ['ts-custom-error-3.3.1.txt', 'zxing-library-0.23.0.txt', 'zxing-text-encoding-0.9.0.txt']],
])
for (const [directory, allowed] of publicTree) {
  const root = join(fileURLToPath(new URL('./public', import.meta.url)), directory)
  if (!lstatSync(root).isDirectory()) throw new Error('Unexpected public asset directory')
  const names = readdirSync(root)
  if (names.length !== allowed.length || names.some(name => !allowed.includes(name))) {
    throw new Error('Unexpected public asset list; check web/public')
  }
  for (const name of names) {
    if (!directory && publicTree.has(name)) continue // Checked as a directory above on its own iteration.
    const info = lstatSync(join(root, name))
    if (!info.isFile() || info.nlink !== 1) throw new Error('Unexpected public asset type')
  }
}

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) },
  },
  server: {
    host: '127.0.0.1',
    proxy: { '/api': 'http://127.0.0.1:8080' },
  },
  preview: { host: '127.0.0.1' },
  build: { manifest: true },
})
