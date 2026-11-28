// 构建包装：把 esbuild 的临时目录固定到仓库内。
//
// 在受限的 Windows 环境（沙箱、部分杀软、组策略）里，esbuild 清理系统临时目录
// 下的中间文件会被拒绝，构建以 `[vite:esbuild-transpile] remove ...: Access is
// denied` 失败。把 TMP/TEMP/TMPDIR 指到站点目录内（已被 .gitignore 忽略）即可。
import { mkdirSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = dirname(dirname(fileURLToPath(import.meta.url)))
const tmp = join(root, '.tmp')
mkdirSync(tmp, { recursive: true })

const res = spawnSync(
  process.execPath,
  [join(root, 'node_modules/vitepress/bin/vitepress.js'), 'build'],
  { cwd: root, env: { ...process.env, TMP: tmp, TEMP: tmp, TMPDIR: tmp }, stdio: 'inherit' }
)
process.exit(res.status ?? 1)
