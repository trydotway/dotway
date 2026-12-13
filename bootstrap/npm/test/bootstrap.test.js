'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { DEFAULT_SERVER, ensureHttpsServer, helpText, parseArgs, resolveAutostart } = require('../lib/bootstrap');

test('command parser exposes required commands and flags', () => {
  const value = parseArgs(['install', '--dry-run', '--no-autostart']);
  assert.equal(value.command, 'install');
  assert.equal(value.dryRun, true);
  assert.equal(value.noAutostart, true);
  for (const command of ['enroll', 'status', 'diagnostics', 'uninstall']) {
    assert.equal(parseArgs([command]).command, command);
  }
});

test('build-from-source escape hatch is not part of the public bootstrap', () => {
  assert.throws(() => parseArgs(['install', '--source-dir', '/private/source']), /Unknown option/);
  assert.doesNotMatch(helpText(), /source-dir|install Go|Go toolchain/i);
});

test('production default uses trydotway Gateway; UAT can be explicit', () => {
  assert.equal(DEFAULT_SERVER, 'https://mcp.trydotway.com');
  assert.equal(parseArgs(['enroll', '--server', 'https://mcp-uat.trydotway.com']).server, 'https://mcp-uat.trydotway.com');
});

test('no-autostart is explicit and never asks for elevation path', async () => {
  const value = parseArgs(['install', '--no-autostart']);
  assert.equal(await resolveAutostart(value, { os: 'windows' }), false);
});

test('server must be HTTPS and credential-free', () => {
  assert.equal(ensureHttpsServer('https://mcp.trydotway.com/path'), 'https://mcp.trydotway.com');
  assert.throws(() => ensureHttpsServer('http://mcp.trydotway.com'), /HTTPS/);
  assert.throws(() => ensureHttpsServer('https://user:pass@example.com'), /must not contain credentials/);
});
