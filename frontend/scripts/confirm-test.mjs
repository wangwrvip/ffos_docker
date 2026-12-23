// 应用内确认弹窗逻辑测试（无新增依赖，复用 devDependency typescript 转译源码后在 Node 中运行）。
// 覆盖：askConfirm 展示状态、resolveConfirm 结算、重复结算不重复 resolve、
// 新请求取消旧请求避免 Promise 悬挂、resetConfirmState 复位。
import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript'

const scriptDir = path.dirname(fileURLToPath(import.meta.url))
const frontendDir = path.resolve(scriptDir, '..')
const sourcePath = path.join(frontendDir, 'src', 'confirm.ts')

// 在 frontend/node_modules 下建临时目录，使转译后的模块能解析到已安装的 vue，
// 测试结束后在 finally 中递归清理。
const tempDir = await mkdtemp(path.join(frontendDir, 'node_modules', '.confirm-test-'))
try {
  const source = await readFile(sourcePath, 'utf8')
  const transpiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2020,
    },
    fileName: 'confirm.ts',
  }).outputText
  const modulePath = path.join(tempDir, 'confirm.mjs')
  await writeFile(modulePath, transpiled, 'utf8')
  const mod = await import(pathToFileURL(modulePath).href)

  // 1. askConfirm 写入状态并返回 Promise；resolveConfirm(true) 结算为 true。
  mod.resetConfirmState()
  const first = mod.askConfirm('删除容器？', { title: '删除容器', danger: true, confirmText: '删除' })
  assert.equal(mod.confirmState.visible, true)
  assert.equal(mod.confirmState.message, '删除容器？')
  assert.equal(mod.confirmState.title, '删除容器')
  assert.equal(mod.confirmState.confirmText, '删除')
  assert.equal(mod.confirmState.cancelText, '取消')
  assert.equal(mod.confirmState.danger, true)
  mod.resolveConfirm(true)
  assert.equal(await first, true)
  assert.equal(mod.confirmState.visible, false)

  // 2. 取消返回 false；重复结算不会改变已结算结果，也不会抛错。
  const second = mod.askConfirm('确认？')
  mod.resolveConfirm(false)
  mod.resolveConfirm(true)
  assert.equal(await second, false)

  // 3. 新的确认请求会先以 false 结束旧请求，防止旧 Promise 永久悬挂。
  const oldReq = mod.askConfirm('旧请求')
  const newReq = mod.askConfirm('新请求', { title: '新标题' })
  assert.equal(await oldReq, false)
  assert.equal(mod.confirmState.message, '新请求')
  assert.equal(mod.confirmState.title, '新标题')
  mod.resolveConfirm(true)
  assert.equal(await newReq, true)

  // 4. 重复 resolve 关闭状态下调用应为空操作。
  mod.resolveConfirm(true)
  assert.equal(mod.confirmState.visible, false)

  // 5. 默认文案与复位行为。
  const defaults = mod.askConfirm('默认')
  assert.equal(mod.confirmState.title, '请确认')
  assert.equal(mod.confirmState.confirmText, '确定')
  assert.equal(mod.confirmState.cancelText, '取消')
  assert.equal(mod.confirmState.danger, false)
  mod.resetConfirmState()
  assert.equal(await defaults, false)
  assert.equal(mod.confirmState.visible, false)

  console.log('confirm logic test: PASS')
} finally {
  await rm(tempDir, { recursive: true, force: true })
}
