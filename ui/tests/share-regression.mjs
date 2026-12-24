import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(new URL('../src/utils/share.ts', import.meta.url), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: {
    target: ts.ScriptTarget.ES2022,
    module: ts.ModuleKind.ES2022,
  },
})
const { rawToShareUri } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

const node = {
  type: 'vless',
  server: 'example.com',
  port: 443,
  uuid: '00000000-0000-4000-8000-000000000001',
}

test('share links require a valid explicit port', () => {
  for (const port of [undefined, null, '', ' ', 0, -1, 65536, '443x']) {
    assert.equal(rawToShareUri({ ...node, port }), '')
  }
  assert.match(rawToShareUri(node), /^vless:\/\/.+@example\.com:443/)
})

test('share links require protocol credentials', () => {
  for (const uuid of [undefined, null, '', ' ']) {
    assert.equal(rawToShareUri({ ...node, uuid }), '')
  }
  for (const password of [undefined, null, '', ' ']) {
    assert.equal(rawToShareUri({ ...node, type: 'trojan', password }), '')
  }
})

test('share links reject unrepresentable vless options', () => {
  assert.equal(rawToShareUri({ ...node, encryption: 'unsupported' }), '')
  assert.equal(rawToShareUri({ ...node, 'packet-encoding': 'xudp' }), '')
  assert.notEqual(rawToShareUri({ ...node, encryption: 'none' }), '')
})

test('websocket headers must be representable without loss', () => {
  for (const network of ['ws', 'httpupgrade']) {
    assert.equal(rawToShareUri({
      ...node,
      network,
      'ws-opts': { headers: { Host: 'example.com', Authorization: 'secret' } },
    }), '')
    const uri = rawToShareUri({
      ...node,
      network,
      'ws-opts': { headers: { hOsT: 'example.com' } },
    })
    assert.match(uri, /host=example\.com/)
  }
})

test('http options must be representable without loss', () => {
  assert.equal(rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': { headers: { Host: 'example.com', Authorization: 'secret' } },
  }), '')
  assert.equal(rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': { headers: [] },
  }), '')
  assert.equal(rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': { host: ['one.example', 'two.example'] },
  }), '')
  assert.equal(rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': { path: ['/one', '/two'] },
  }), '')
  // Host header values are lists in clash form: multi-value and
  // duplicate-key shapes cannot collapse into one host parameter.
  assert.equal(rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': { headers: { Host: ['one.example', 'two.example'] } },
  }), '')
  assert.equal(rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': { headers: { Host: 'one.example', host: 'two.example' } },
  }), '')
  // headers.Host conflicting with http.host is ambiguous, not droppable.
  assert.equal(rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': {
      headers: { hOsT: 'header.example' },
      host: ['host.example'],
      path: ['/one'],
    },
  }), '')
  const uri = rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': {
      headers: { hOsT: ['host.example'] },
      host: ['host.example'],
      path: ['/one'],
    },
  })
  assert.match(uri, /path=%2Fone/)
  assert.match(uri, /host=host\.example/)
  // String host/path shapes are representable and must not be dropped.
  const stringUri = rawToShareUri({
    ...node,
    network: 'http',
    'http-opts': { host: 'host.example', path: '/one' },
  })
  assert.match(stringUri, /path=%2Fone/)
  assert.match(stringUri, /host=host\.example/)
})

test('ECH config is preserved for trojan and vless share links', () => {
  const config = 'Y2hhbmdlZC1FQ0g+/='
  const trojanUri = rawToShareUri({
    ...node,
    type: 'trojan',
    password: 'secret',
    'ech-opts': { enable: true, config },
  })
  assert.ok(trojanUri.includes(`ech=${encodeURIComponent(config)}`))

  const disabledTrojanUri = rawToShareUri({
    ...node,
    type: 'trojan',
    password: 'secret',
    'ech-opts': { enable: false, config },
  })
  assert.doesNotMatch(disabledTrojanUri, /(?:\?|&)ech=/)

  const missingConfigTrojanUri = rawToShareUri({
    ...node,
    type: 'trojan',
    password: 'secret',
    'ech-opts': { enable: true },
  })
  assert.doesNotMatch(missingConfigTrojanUri, /(?:\?|&)ech=/)

  const vlessUri = rawToShareUri({
    ...node,
    type: 'vless',
    uuid: 'test-uuid',
    'ech-opts': { enable: true, config },
  })
  assert.ok(vlessUri.includes(`ech=${encodeURIComponent(config)}`))

  const realityTrojanUri = rawToShareUri({
    ...node,
    type: 'trojan',
    password: 'secret',
    'reality-opts': { 'public-key': 'test-public-key' },
    'ech-opts': { enable: true, config },
  })
  assert.match(realityTrojanUri, /security=reality/)
  assert.doesNotMatch(realityTrojanUri, /(?:\?|&)ech=/)

  const realityVlessUri = rawToShareUri({
    ...node,
    type: 'vless',
    uuid: 'test-uuid',
    'reality-opts': { 'public-key': 'test-public-key' },
    'ech-opts': { enable: true, config },
  })
  assert.match(realityVlessUri, /security=reality/)
  assert.doesNotMatch(realityVlessUri, /(?:\?|&)ech=/)
})

test('h2 host values must be representable without loss', () => {
  assert.equal(rawToShareUri({
    ...node,
    network: 'h2',
    'h2-opts': { host: ['one.example', 'two.example'] },
  }), '')

  const stringUri = rawToShareUri({
    ...node,
    network: 'h2',
    'h2-opts': { host: 'host.example' },
  })
  assert.match(stringUri, /host=host\.example/)

  const arrayUri = rawToShareUri({
    ...node,
    network: 'h2',
    'h2-opts': { host: ['host.example'] },
  })
  assert.match(arrayUri, /host=host\.example/)
})
