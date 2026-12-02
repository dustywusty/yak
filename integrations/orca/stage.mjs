// Build a standalone plugin from the checked-out integration and viewer sources.
import {cp, mkdir, mkdtemp, readdir, rename, rm} from 'node:fs/promises'
import {dirname, join, resolve} from 'node:path'
import {fileURLToPath} from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const target = process.argv[2]
if (process.argv.length !== 3 || !target) throw new Error('Usage: node stage.mjs NEW_PLUGIN_DIRECTORY')
const output = resolve(target)
await mkdir(dirname(output), {recursive: true})
const staging = await mkdtemp(join(dirname(output), '.yak-stage-'))
try {
  // rename can replace an empty directory, but never overwrite an earlier package.
  const existing = await readdir(output).catch(error => {
    if (error.code !== 'ENOENT') throw error
    return []
  })
  if (existing.length) throw new Error('Choose a new or empty plugin directory.')
  for (const entry of ['orca-plugin.json', 'routes.mjs', 'worker.mjs', 'local-session.mjs', 'panel', 'README.md', 'CLI.md', 'agent-cli', 'LICENSE', 'screenshots']) {
    await cp(join(here, entry), join(staging, entry), {recursive: true})
  }
  await cp(join(here, '../../skills/yak'), join(staging, 'skills/yak'), {recursive: true})
  await mkdir(join(staging, 'test'))
  for (const test of ['panel-browser.mjs', 'routes.test.mjs', 'agent-cli.test.mjs']) {
    await cp(join(here, 'test', test), join(staging, 'test', test))
  }
  const shared = join(staging, 'shared')
  await mkdir(shared)
  for (const asset of ['appearance.js', 'palettes.css', 'wordmark.css', 'live-changes.js', 'live-changes.css', 'operator.js', 'skin-kit.js', 'wire-json.js']) {
    await cp(join(here, '../../examples/viewer/static', asset), join(shared, asset))
  }
  await rename(staging, output)
  console.log(output)
} finally {
  await rm(staging, {recursive: true, force: true})
}
