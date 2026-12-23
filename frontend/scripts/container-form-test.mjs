// 容器运行表单逻辑测试（无新增依赖，复用 devDependency typescript 转译源码后在 Node 中运行）。
// 覆盖：飞牛核心运行参数组装、空白行忽略、命令分词/引号、能力归一化与各字段校验错误。
import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript'

const scriptDir = path.dirname(fileURLToPath(import.meta.url))
const frontendDir = path.resolve(scriptDir, '..')
const sourcePath = path.join(frontendDir, 'src', 'containerForm.ts')

// 在 frontend/node_modules 下建临时目录，使转译后的模块能正常导入；测试结束后清理。
const tempDir = await mkdtemp(path.join(frontendDir, 'node_modules', '.container-form-test-'))
try {
  const source = await readFile(sourcePath, 'utf8')
  const transpiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2020,
    },
    fileName: 'containerForm.ts',
  }).outputText
  const modulePath = path.join(tempDir, 'containerForm.mjs')
  await writeFile(modulePath, transpiled, 'utf8')
  const mod = await import(pathToFileURL(modulePath).href)

  /** 构造最小表单输入，测试内按需覆盖字段。 */
  const base = {
    name: 'web_1',
    image: 'nginx:latest',
    restartPolicy: 'no',
    network: '',
    memoryMiB: '',
    cpuCores: '',
    privileged: false,
    capAdd: '',
    capDrop: '',
    command: '',
    ports: [],
    mounts: [],
    env: [],
  }

  // 1. 完整参数映射：字段类型、单位换算、能力归一化、只读挂载与协议。
  assert.deepEqual(
    mod.buildContainerRunRequest({
      ...base,
      restartPolicy: 'unless-stopped',
      network: 'mynet',
      memoryMiB: '512',
      cpuCores: '0.5',
      privileged: true,
      capAdd: 'net_admin, SYS_TIME net_admin',
      capDrop: 'MKNOD',
      command: 'nginx -g "daemon off;"',
      ports: [
        { hostPort: '8080', containerPort: '80', protocol: 'tcp' },
        { hostPort: 5353, containerPort: 53, protocol: 'udp' },
      ],
      mounts: [
        { hostPath: '/data', containerPath: '/usr/share/nginx/html', readOnly: true },
        { hostPath: '/logs', containerPath: '/var/log/nginx', readOnly: false },
      ],
      env: [
        { key: 'TZ', value: 'Asia/Shanghai' },
        { key: 'EMPTY', value: '' },
      ],
    }),
    {
      name: 'web_1',
      image: 'nginx:latest',
      restartPolicy: 'unless-stopped',
      network: 'mynet',
      memory: 536870912,
      nanoCpus: 500000000,
      privileged: true,
      capAdd: ['NET_ADMIN', 'SYS_TIME'],
      capDrop: ['MKNOD'],
      cmd: ['nginx', '-g', 'daemon off;'],
      ports: [
        { hostPort: 8080, containerPort: 80, protocol: 'tcp' },
        { hostPort: 5353, containerPort: 53, protocol: 'udp' },
      ],
      volumes: [
        { hostPath: '/data', containerPath: '/usr/share/nginx/html', readOnly: true },
        { hostPath: '/logs', containerPath: '/var/log/nginx' },
      ],
      env: ['TZ=Asia/Shanghai', 'EMPTY='],
    },
  )

  // 2. 最小输入只保留必填项与默认重启策略。
  assert.deepEqual(
    mod.buildContainerRunRequest({ ...base, image: 'alpine' }),
    { name: 'web_1', image: 'alpine', restartPolicy: 'no' },
  )

  // 3. 动态行中的空白项忽略；单引号命令与转义空格正确分词；能力去重并大写。
  assert.deepEqual(
    mod.buildContainerRunRequest({
      ...base,
      capAdd: 'net_admin, NET_ADMIN',
      command: `sh -c 'echo hi' arg\\ with\\ space`,
      ports: [{ hostPort: ' ', containerPort: '', protocol: 'tcp' }],
      mounts: [{ hostPath: '', containerPath: '', readOnly: false }],
      env: [{ key: '', value: '' }],
    }),
    {
      name: 'web_1',
      image: 'nginx:latest',
      restartPolicy: 'no',
      capAdd: ['NET_ADMIN'],
      cmd: ['sh', '-c', 'echo hi', 'arg with space'],
    },
  )

  // 4. 各字段非法输入应给出明确中文错误。
  const cases = [
    [{ name: 'a', image: 'alpine' }, /容器名需为 2-64 个字符/],
    [{ name: 'bad name', image: 'alpine' }, /容器名只能包含/],
    [{ name: 'web', image: '' }, /请输入镜像/],
    [{ name: 'web', image: 'nginx latest' }, /镜像引用格式/],
    [{ name: 'web', image: 'alpine', restartPolicy: 'sometimes' }, /重启策略/],
    [{ name: 'web', image: 'alpine', network: 'bad net' }, /网络名称/],
    [{ name: 'web', image: 'alpine', memoryMiB: '0' }, /内存限制/],
    [{ name: 'web', image: 'alpine', memoryMiB: 'abc' }, /内存限制/],
    [{ name: 'web', image: 'alpine', cpuCores: '-1' }, /CPU 限制/],
    [{ name: 'web', image: 'alpine', cpuCores: 'abc' }, /CPU 限制/],
    [{ name: 'web', image: 'alpine', cpuCores: '999999999999999999999' }, /CPU 限制/],
    [{ name: 'web', image: 'alpine', command: `sh -c 'unterminated` }, /命令格式/],
    [{ name: 'web', image: 'alpine', capAdd: 'NET-ADMIN' }, /能力名称/],
    [{ name: 'web', image: 'alpine', capDrop: 'BAD-CAP' }, /能力名称/],
    [{ name: 'web', image: 'alpine', capAdd: 'A'.repeat(65) }, /能力名称/],
    [
      { name: 'web', image: 'alpine', ports: [{ hostPort: '', containerPort: '80', protocol: 'tcp' }] },
      /端口映射/,
    ],
    [
      { name: 'web', image: 'alpine', ports: [{ hostPort: '70000', containerPort: '80', protocol: 'tcp' }] },
      /端口/,
    ],
    [
      { name: 'web', image: 'alpine', ports: [{ hostPort: '8080', containerPort: '80', protocol: 'icmp' }] },
      /协议/,
    ],
    [
      { name: 'web', image: 'alpine', mounts: [{ hostPath: 'data', containerPath: '/data', readOnly: false }] },
      /绝对路径/,
    ],
    [
      { name: 'web', image: 'alpine', env: [{ key: '', value: 'x' }] },
      /环境变量/,
    ],
    [
      { name: 'web', image: 'alpine', env: [{ key: 'BAD KEY', value: 'x' }] },
      /环境变量/,
    ],
    [
      { name: 'web', image: 'alpine', env: [{ key: 'A', value: 'x\ny' }] },
      /环境变量/,
    ],
  ]
  for (const [input, pattern] of cases) {
    assert.throws(() => mod.buildContainerRunRequest({ ...base, ...input }), pattern, JSON.stringify(input))
  }

  // 5. 镜像默认暴露端口转换为待填端口映射行：本地端口默认等于容器端口与协议。
  assert.deepEqual(
    mod.defaultPortRows([
      { port: 53, protocol: 'udp' },
      { port: 80, protocol: 'tcp' },
      { port: 443, protocol: '' },
      { port: 0, protocol: 'tcp' },
      { port: 70000, protocol: 'tcp' },
    ]),
    [
      { hostPort: '53', containerPort: '53', protocol: 'udp' },
      { hostPort: '80', containerPort: '80', protocol: 'tcp' },
      { hostPort: '443', containerPort: '443', protocol: 'tcp' },
    ],
  )
  assert.deepEqual(mod.defaultPortRows([]), [])

  console.log('container form logic test: PASS')
} finally {
  await rm(tempDir, { recursive: true, force: true })
}
