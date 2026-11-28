// 重新生成节点手册截图（site/public/shots/nodes/*.jpg）。
//
// 前置条件：
//   1. 本地跑起 Herald（默认 http://127.0.0.1:8080），且已有 docs 用户与 docs-<node> 路由；
//      路由里放该节点的最小示例（可直接照抄 docs 里的「完整示例」）。
//   2. 在 site/scripts 下临时安装 puppeteer-core：
//        cd site && npm i --no-save puppeteer-core
//   3. 本机有 Edge：默认取 Program Files (x86) 路径，可用 EDGE_PATH 覆盖。
//
// 用法：
//   DOCS_USER=docs DOCS_PASS=docs-pass-2026 node scripts/shoot-node-shots.mjs
//
// 说明：脚本用无头 Edge 登录、打开 /#/workflow/docs-<node>、点击目标节点，
// 隐藏调色板/护栏/示例数据卡片后截图，保证每张图都是"画布 + 节点配置"。
import puppeteer from 'puppeteer-core'
import fs from 'node:fs'

const BASE = process.env.DOCS_BASE_URL || 'http://127.0.0.1:8080'
const EDGE = process.env.EDGE_PATH || 'C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe'
const USER = process.env.DOCS_USER || 'docs'
const PASS = process.env.DOCS_PASS || 'docs-pass-2026'
const OUT = 'public/shots/nodes'

const targets = {
  send: 's1', condition: 'c1', switch: 'sw1', transform: 't1', template: 'tpl1',
  script: 'sc1', loop: 'l1', break: 'br1', fanout: 'f1', merge: 'm1',
  delay: 'd1', 'wait-until': 'w1', 'error-handler': 'eh1',
}

fs.mkdirSync(OUT, { recursive: true })
const login = await fetch(BASE + '/v1/auth/login', {
  method: 'POST', headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ username: USER, password: PASS }),
}).then((r) => r.json())
if (!login.token) throw new Error('登录失败：检查 DOCS_USER / DOCS_PASS')

const browser = await puppeteer.launch({
  executablePath: EDGE, headless: true,
  args: ['--no-first-run', '--disable-features=Translate'],
})
const page = await browser.newPage()
await page.setViewport({ width: 1560, height: 1260, deviceScaleFactor: 1.5 })
await page.goto(BASE + '/', { waitUntil: 'domcontentloaded' })
await page.evaluate((t) => localStorage.setItem('herald_token', t), login.token)

for (const [type, nodeId] of Object.entries(targets)) {
  await page.goto(`${BASE}/#/workflow/docs-${type}`, { waitUntil: 'networkidle0' })
  await page.waitForSelector(`.react-flow__node[data-id="${nodeId}"]`, { timeout: 15000 })
  await new Promise((r) => setTimeout(r, 500))
  await page.click('.react-flow__controls-fitview').catch(() => {})
  await new Promise((r) => setTimeout(r, 400))
  await page.click(`[data-id="${nodeId}"]`)
  await new Promise((r) => setTimeout(r, 500))
  await page.evaluate(() => {
    const side = document.querySelector('.flow-side')
    if (side) {
      [...side.children].forEach((el, i) => { if (i !== 1) el.style.display = 'none' })
      side.scrollTop = 0
    }
    document.querySelectorAll('img.brand-icon').forEach((img) => { img.style.visibility = 'hidden' })
    window.scrollTo(0, 0)
  })
  await new Promise((r) => setTimeout(r, 300))
  const file = `${OUT}/${type}.jpg`
  await page.screenshot({ path: file, type: 'jpeg', quality: 84 })
  console.log(`${type} -> ${file}`)
}

await browser.close()
