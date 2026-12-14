'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {
  beginBinarySwap,
  commitBinarySwap,
  homePaths,
  prepareNativeAgent,
  rollbackBinarySwap,
  safeArchiveEntry,
  validateNativeRelease
} = require('../lib/installer');

const platform = { os: 'linux', arch: 'amd64', key: 'linux-amd64', exe: '' };
const quietLog = { step() {}, ok() {}, warn() {}, error() {} };

function fixtureManifest(overrides = {}) {
  return {
    schema: 1,
    enabled: true,
    version: '2.0.0-rc.4',
    channel: 'rc',
    sourceCommit: 'a'.repeat(40),
    allowedHosts: ['github.com'],
    artifacts: {
      'linux-amd64': {
        url: 'https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.4/dotway-agent.tar.gz',
        sha256: 'b'.repeat(64),
        size: 7,
        format: 'tar.gz',
        entry: 'dotway-agent-2.0.0-rc.4-linux-amd64'
      }
    },
    ...overrides
  };
}

test('release manifest is fail-closed until approved', () => {
  const disabled = fixtureManifest({ enabled: false });
  assert.throws(() => validateNativeRelease(disabled, platform), /not yet approved/);
});

test('release manifest rejects missing checksum and unsafe archive entry', () => {
  const missingHash = fixtureManifest();
  missingHash.artifacts['linux-amd64'].sha256 = '';
  assert.throws(() => validateNativeRelease(missingHash, platform), /SHA-256/);

  const unsafe = fixtureManifest();
  unsafe.artifacts['linux-amd64'].entry = '../dotway-agent';
  assert.throws(() => validateNativeRelease(unsafe, platform), /unsafe/);
  assert.equal(safeArchiveEntry('../dotway-agent'), null);
  assert.equal(safeArchiveEntry('/tmp/dotway-agent'), null);
});

test('prepareNativeAgent downloads with exact pinned size/hash and stages only expected Agent', async () => {
  const dir = fs.mkdtempSync(path.join(__dirname, '.tmp-dotway-native-'));
  const paths = homePaths(platform, dir);
  const manifest = fixtureManifest();
  let seen;
  const prepared = await prepareNativeAgent(platform, paths, quietLog, {
    manifest,
    downloadFn: async (url, archive, options) => {
      seen = { url, options };
      fs.writeFileSync(archive, 'archive');
      return { checksum: options.expectedSha256, bytes: options.expectedSize, url };
    },
    extractFn: (_platform, _archive, destination, artifact) => {
      fs.mkdirSync(destination, { recursive: true });
      const output = path.join(destination, artifact.entry);
      fs.writeFileSync(output, '#!/bin/sh\necho dotway-agent 2.0.0-rc.4\n', { mode: 0o755 });
      return output;
    }
  });

  assert.equal(seen.url, manifest.artifacts['linux-amd64'].url);
  assert.equal(seen.options.expectedSha256, 'b'.repeat(64));
  assert.equal(seen.options.expectedSize, 7);
  assert.equal(prepared.version, '2.0.0-rc.4');
  assert.equal(prepared.sourceCommit, 'a'.repeat(40));
  assert.equal(prepared.trust, 'pinned-public-github-release');
  assert.equal(fs.existsSync(prepared.output), true);
  fs.rmSync(prepared.staging, { recursive: true, force: true });
  fs.rmSync(dir, { recursive: true, force: true });
});

test('dry-run does not bypass a disabled release into an installable artifact', async () => {
  const dir = fs.mkdtempSync(path.join(__dirname, '.tmp-dotway-dry-'));
  const paths = homePaths(platform, dir);
  const prepared = await prepareNativeAgent(platform, paths, quietLog, {
    dryRun: true,
    manifest: fixtureManifest({ enabled: false })
  });
  assert.equal(prepared.output, null);
  assert.equal(prepared.trust, 'release-gate-pending');
  fs.rmSync(dir, { recursive: true, force: true });
});

test('existing Dotway repair swaps binary but preserves state; rollback restores prior binary', () => {
  const dir = fs.mkdtempSync(path.join(__dirname, '.tmp-dotway-repair-'));
  const target = path.join(dir, 'bin', 'dotway-agent');
  const state = path.join(dir, 'state', 'identity.pem');
  fs.mkdirSync(path.dirname(target), { recursive: true });
  fs.mkdirSync(path.dirname(state), { recursive: true });
  fs.writeFileSync(target, 'old-binary');
  fs.writeFileSync(state, 'identity-sentinel');

  const staged = path.join(dir, 'new-agent');
  fs.writeFileSync(staged, 'new-binary');
  let tx = beginBinarySwap(staged, target);
  assert.equal(fs.readFileSync(target, 'utf8'), 'new-binary');
  assert.equal(fs.readFileSync(state, 'utf8'), 'identity-sentinel');
  rollbackBinarySwap(tx);
  assert.equal(fs.readFileSync(target, 'utf8'), 'old-binary');
  assert.equal(fs.readFileSync(state, 'utf8'), 'identity-sentinel');

  const staged2 = path.join(dir, 'new-agent-2');
  fs.writeFileSync(staged2, 'new-binary-2');
  tx = beginBinarySwap(staged2, target);
  commitBinarySwap(tx);
  assert.equal(fs.readFileSync(target, 'utf8'), 'new-binary-2');
  assert.equal(fs.readFileSync(state, 'utf8'), 'identity-sentinel');
  fs.rmSync(dir, { recursive: true, force: true });
});
