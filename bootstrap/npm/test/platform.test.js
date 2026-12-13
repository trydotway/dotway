'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { detectPlatform } = require('../lib/platform');

test('detects supported OS/arch matrix', () => {
  const cases = [
    ['linux', 'x64', 'linux-amd64'],
    ['linux', 'arm64', 'linux-arm64'],
    ['darwin', 'x64', 'darwin-amd64'],
    ['darwin', 'arm64', 'darwin-arm64'],
    ['win32', 'x64', 'windows-amd64'],
    ['win32', 'arm64', 'windows-arm64']
  ];
  for (const [platform, arch, key] of cases) {
    assert.equal(detectPlatform({ platform, arch, env: {} }).key, key);
  }
});

test('rejects Android bootstrap', () => {
  assert.throws(
    () => detectPlatform({ platform: 'linux', arch: 'arm64', env: { ANDROID_ROOT: '/system' } }),
    /Android is not installed through npx/
  );
});
