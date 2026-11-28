// 构建包装：把 esbuild 的临时目录固定到仓库内。
//
// 在受限的 Windows 环境（沙箱、部分杀软、组策略）里，esbuild 清理系统临时目录
// 下的中间文件会被拒绝，构建以 `[vite:esbuild-transpile] remove ...: Access is
// denied` 失败。把 TMP/TEMP/TMPDIR 指到项目内（已被 .gitignore 忽略）即可绕开。
import { mkdirSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = dirname(dirname(fileURLToPath(import.meta.url)))
const tmp = join(root, '.tmp')
mkdirSync(tmp, { recursive: true })

const env = { ...process.env, TMP: tmp, TEMP: tmp, TMPDIR: tmp }

/** 依次执行本地依赖里的可执行脚本，任一步失败即退出。 */
function run(label, script, args) {
  const res = spawnSync(process.execPath, [join(root, script), ...args], {
    cwd: root,
    env,
    stdio: 'inherit'
  })
  if (res.status !== 0) {
    console.error(`${label} 失败（exit ${res.status ?? 'unknown'}）`)
    process.exit(res.status ?? 1)
  }
}

run('类型检查', 'node_modules/typescript/bin/tsc', ['--noEmit'])
run('打包', 'node_modules/vite/bin/vite.js', ['build'])
