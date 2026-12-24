// 容器页快捷操作逻辑测试（无新增依赖，复用 devDependency typescript 转译源码后在 Node 中运行）。
// 覆盖：快捷访问端口过滤、访问 URL 构造与非法输入、详情 panel 白名单、Host Bridge/独立页打开分支。
import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript'

const scriptDir = path.dirname(fileURLToPath(import.meta.url))
const frontendDir = path.resolve(scriptDir, '..')
const sourcePath = path.join(frontendDir, 'src', 'containerActions.ts')

// 在 frontend/node_modules 下建临时目录，使转译后的模块能正常导入；测试结束后清理。
const tempDir = await mkdtemp(path.join(frontendDir, 'node_modules', '.container-actions-test-'))
try {
  const source = await readFile(sourcePath, 'utf8')
  const transpiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2020,
    },
    fileName: 'containerActions.ts',
  }).outputText
  const modulePath = path.join(tempDir, 'containerActions.mjs')
  await writeFile(modulePath, transpiled, 'utf8')
  const mod = await import(pathToFileURL(modulePath).href)

  // 1. 快捷访问端口：仅运行中容器的有效 TCP 公开端口；UDP、无公开端口、非法端口忽略。
  assert.deepEqual(
    mod.listQuickAccessPorts({
      state: 'running',
      ports: [
        { ip: '0.0.0.0', privatePort: 80, publicPort: 8080, type: 'tcp' },
        { ip: '0.0.0.0', privatePort: 53, publicPort: 5353, type: 'udp' },
        { ip: '0.0.0.0', privatePort: 8081, publicPort: 0, type: 'tcp' },
        { ip: '0.0.0.0', privatePort: 8082, publicPort: 70000, type: 'tcp' },
        { ip: '0.0.0.0', privatePort: 443, publicPort: 8443, type: 'tcp' },
        { ip: '::', privatePort: 80, publicPort: 8080, type: 'TCP' },
      ],
    }),
    [
      { publicPort: 8080, privatePort: 80, protocol: 'tcp' },
      { publicPort: 8443, privatePort: 443, protocol: 'tcp' },
    ],
  )
  assert.deepEqual(
    mod.listQuickAccessPorts({
      state: 'exited',
      ports: [{ ip: '', privatePort: 80, publicPort: 8080, type: 'tcp' }],
    }),
    [],
  )
  assert.deepEqual(mod.listQuickAccessPorts({ state: 'running', ports: [] }), [])

  // 2. 访问 URL：仅接受 http/https、非空主机与 1-65535 整数端口；IPv6 主机保留方括号。
  assert.equal(mod.buildAccessURL('http:', '192.168.1.10', 8080), 'http://192.168.1.10:8080')
  assert.equal(mod.buildAccessURL('https:', 'nas.example.com', 443), 'https://nas.example.com:443')
  assert.equal(mod.buildAccessURL('http:', '[::1]', 8080), 'http://[::1]:8080')
  assert.throws(() => mod.buildAccessURL('javascript:', 'host', 80), /协议/)
  assert.throws(() => mod.buildAccessURL('http:', '', 80), /主机/)
  assert.throws(() => mod.buildAccessURL('http:', 'host', 0), /端口/)
  assert.throws(() => mod.buildAccessURL('http:', 'host', 70000), /端口/)
  assert.throws(() => mod.buildAccessURL('http:', 'host', 80.5), /端口/)
  // URL 解析后不得夹带用户名、路径、查询串、hash 或被重写为其他主机。
  assert.throws(() => mod.buildAccessURL('http:', 'user@host', 80), /主机/)
  assert.throws(() => mod.buildAccessURL('http:', 'host/x', 80), /主机/)
  assert.throws(() => mod.buildAccessURL('http:', 'host?x=1', 80), /主机/)
  assert.throws(() => mod.buildAccessURL('http:', 'host#f', 80), /主机/)
  assert.throws(() => mod.buildAccessURL('http:', '127.1', 80), /主机/)

  // 3. 详情 panel query 白名单：未知值忽略。
  assert.equal(mod.panelFromQuery('terminal'), 'terminal')
  assert.equal(mod.panelFromQuery('logs'), 'logs')
  assert.equal(mod.panelFromQuery('unknown'), '')
  assert.equal(mod.panelFromQuery(undefined), '')
  assert.equal(mod.panelFromQuery(['terminal', 'logs']), '')

  // 4. 打开链接：iframe 内发送 ffos:open Host Bridge；独立页回退 window.open；非法 URL 拒绝。
  const calls = []
  const fakeWindow = {
    open: (...args) => {
      calls.push(['open', ...args])
      return null
    },
  }
  fakeWindow.parent = {
    postMessage: (message, targetOrigin) => calls.push(['postMessage', message, targetOrigin]),
  }
  globalThis.window = fakeWindow
  mod.openInHostOrTab('http://nas.example.com:8080')
  assert.deepEqual(calls, [
    [
      'postMessage',
      {
        type: 'ffos:open',
        v: 1,
        appId: 'com.ffos.docker',
        url: 'http://nas.example.com:8080',
      },
      '*',
    ],
  ])

  calls.length = 0
  fakeWindow.parent = fakeWindow
  mod.openInHostOrTab('https://nas.example.com:8443/')
  assert.deepEqual(calls, [
    ['open', 'https://nas.example.com:8443/', '_blank', 'noopener,noreferrer'],
  ])

  calls.length = 0
  assert.throws(() => mod.openInHostOrTab('javascript:alert(1)'), /协议/)
  assert.throws(() => mod.openInHostOrTab('http://user:pass@host/'), /用户名/)
  assert.deepEqual(calls, [])

  // 无 window 环境（非浏览器）应明确拒绝，而不是静默失败。
  const savedWindow = globalThis.window
  delete globalThis.window
  assert.throws(() => mod.openInHostOrTab('http://host:8080'), /不支持/)
  globalThis.window = savedWindow

  console.log('container actions logic test: PASS')
} finally {
  delete globalThis.window
  await rm(tempDir, { recursive: true, force: true })
}
