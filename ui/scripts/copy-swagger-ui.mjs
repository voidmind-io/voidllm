// Copies the Swagger UI assets served at /api/docs from node_modules into
// dist/swagger-ui/. Runs after `vite build` so the files are embedded in the
// Go binary with the rest of the SPA. Fails if any source file is missing.
import { copyFileSync, existsSync, mkdirSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
const src = join(root, 'node_modules', 'swagger-ui-dist')
const dest = join(root, 'dist', 'swagger-ui')
const files = ['swagger-ui.css', 'swagger-ui-bundle.js', 'LICENSE', 'NOTICE']

for (const f of files) {
  if (!existsSync(join(src, f))) {
    console.error(`copy-swagger-ui: missing ${join(src, f)}`)
    process.exit(1)
  }
}
mkdirSync(dest, { recursive: true })
for (const f of files) {
  copyFileSync(join(src, f), join(dest, f))
}
