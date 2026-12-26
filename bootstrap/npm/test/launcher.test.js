'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');
const { test } = require('node:test');
const { findBinary, installedGlobally, parsePlan, platformPackage, wantsUpdate } = require('../lib/launcher');
const { language, messages } = require('../lib/text');

process.env.DOTWAY_LANG = 'en';

test('every supported computer has a package', () => {
  assert.equal(platformPackage('win32', 'x64'), '@trydotway/cli-win32-x64');
  assert.equal(platformPackage('darwin', 'arm64'), '@trydotway/cli-darwin-arm64');
  assert.equal(platformPackage('linux', 'ia32'), null);
  assert.equal(platformPackage('android', 'arm64'), null);
});

test('the binary comes from the package of this computer', () => {
  const asked = [];
  const resolve = (name) => { asked.push(name); return '/found'; };
  assert.equal(findBinary({ platform: 'win32', arch: 'arm64', resolve }), '/found');
  assert.equal(findBinary({ platform: 'linux', arch: 'x64', resolve }), '/found');
  assert.deepEqual(asked, ['@trydotway/cli-win32-arm64/bin/dotway.exe', '@trydotway/cli-linux-x64/bin/dotway']);
});

test('problems name a remedy', () => {
  assert.throws(() => findBinary({ platform: 'freebsd', arch: 'x64' }), /does not run on freebsd-x64/);
  assert.throws(() => findBinary({ platform: 'linux', arch: 'x64', resolve: () => { throw new Error('no'); } }), /--include=optional/);
});

test('only a real release number reaches npm', () => {
  assert.equal(parsePlan('{"latest":"2.0.0-rc.12","available":true}').latest, '2.0.0-rc.12');
  for (const latest of ['2.0.0; rm -rf ~', '2.0.0-rc.12 && x', 'latest', '../x', '']) {
    assert.equal(parsePlan(JSON.stringify({ latest, available: true })), null);
  }
  assert.equal(parsePlan('not json'), null);
});

test('a copy that npm -g does not own is not updated in place', () => {
  const found = (stdout, status = 0) => () => ({ status, stdout });
  const realpath = (value) => value.replace('/link', '/real');
  const home = path.join('/real', 'dotway');
  assert.equal(installedGlobally({ npm: found('/link\n'), realpath, home }), true);
  assert.equal(installedGlobally({ npm: found('/other\n'), realpath, home }), false);
  assert.equal(installedGlobally({ npm: found('', 1), realpath, home }), false);
});

test('only "up" from an installed copy looks for a new version first', () => {
  const home = path.join('/usr', 'lib', 'node_modules', 'dotway', 'lib');
  assert.equal(wantsUpdate(['up'], {}, home), true);
  assert.equal(wantsUpdate(['install', '--server', 'https://x.test'], {}, home), true);
  assert.equal(wantsUpdate(['up', '--json'], {}, home), false);
  assert.equal(wantsUpdate(['status'], {}, home), false);
  assert.equal(wantsUpdate([], {}, home), false);
  assert.equal(wantsUpdate(['up'], { DOTWAY_UPDATED: '1' }, home), false);
  assert.equal(wantsUpdate(['up'], {}, path.join('/home', 'a', '.npm', '_npx', 'f00d', 'node_modules', 'dotway', 'lib')), false);
});

test('language', () => {
  assert.equal(language({ LANG: 'vi_VN.UTF-8' }), 'vi');
  assert.equal(language({ DOTWAY_LANG: 'en', LANG: 'vi_VN.UTF-8' }), 'en');
  assert.equal(language({ LANG: 'C.UTF-8' }, () => 'vi-VN'), 'vi');
  assert.equal(language({}, () => { throw new Error('no Intl'); }), 'en');
  assert.deepEqual(Object.keys(messages.vi), Object.keys(messages.en));
});

// The remaining tests start a fake native program through the real launcher.
function fakeInstall(script) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'dotway-launcher-'));
  const home = path.join(root, 'node_modules', 'dotway');
  fs.cpSync(path.join(__dirname, '..'), home, { recursive: true, filter: (from) => !from.includes(path.sep + 'test') });
  const native = path.join(root, 'node_modules', '@trydotway', 'cli-' + process.platform + '-' + process.arch, 'bin');
  fs.mkdirSync(native, { recursive: true });
  fs.writeFileSync(path.join(native, '..', 'package.json'), '{"name":"x","version":"1.0.0"}');
  const binary = path.join(native, 'dotway');
  fs.writeFileSync(binary, '#!/bin/sh\n' + script + '\n', { mode: 0o755 });
  return { root, binary, launcher: path.join(home, 'bin', 'dotway.js') };
}

const posix = { skip: process.platform === 'win32' };

test('arguments, output and exit code pass through', posix, () => {
  const { launcher, root } = fakeInstall('printf "%s|" "$@"; exit 7');
  const result = spawnSync(process.execPath, [launcher, 'config', 'set', 'a b', '--x=1'], { encoding: 'utf8' });
  assert.equal(result.stdout, 'config|set|a b|--x=1|');
  assert.equal(result.status, 7);
  fs.rmSync(root, { recursive: true });
});

test('a missing executable bit is repaired', posix, () => {
  const { launcher, binary, root } = fakeInstall('echo started');
  fs.chmodSync(binary, 0o644);
  assert.equal(spawnSync(process.execPath, [launcher], { encoding: 'utf8' }).stdout, 'started\n');
  fs.rmSync(root, { recursive: true });
});

test('stopping the launcher stops the program', posix, async () => {
  const { launcher, root } = fakeInstall('trap "echo stopped; exit 3" TERM; echo ready; while :; do sleep 0.05; done');
  const child = spawn(process.execPath, [launcher, 'run'], { stdio: ['ignore', 'pipe', 'inherit'] });
  let output = '';
  child.stdout.on('data', (data) => {
    output += data;
    if (output === 'ready\n') child.kill('SIGTERM');
  });
  const code = await new Promise((resolve) => child.on('close', resolve));
  assert.equal(output, 'ready\nstopped\n');
  assert.equal(code, 3);
  fs.rmSync(root, { recursive: true });
});

test('an update that npm refuses changes nothing else', posix, () => {
  const { launcher, root } = fakeInstall('case "$*" in "update --check --json") echo \'{"latest":"9.9.9","current":"1.0.0","available":true}\';; *) echo "ran $*";; esac');
  const tools = path.join(root, 'tools');
  fs.mkdirSync(tools);
  fs.writeFileSync(path.join(tools, 'npm'), '#!/bin/sh\nif [ "$1" = root ]; then echo "' + path.join(root, 'node_modules') + '"; else echo "npm $*"; exit ${NPM_EXIT:-0}; fi\n', { mode: 0o755 });
  const env = { ...process.env, PATH: tools + path.delimiter + process.env.PATH };
  const refused = spawnSync(process.execPath, [launcher, 'update'], { encoding: 'utf8', env: { ...env, NPM_EXIT: '243' } });
  assert.equal(refused.status, 1);
  assert.match(refused.stderr, /nothing else was changed/);
  assert.doesNotMatch(refused.stdout, /__after-update/);
  const done = spawnSync(process.execPath, [launcher, 'update'], { encoding: 'utf8', env });
  assert.match(done.stdout, /npm install -g dotway@9\.9\.9 --no-fund --no-audit\nran __after-update/);
  assert.equal(done.status, 0);
  fs.rmSync(root, { recursive: true });
});

test('up updates first, and still runs when npm cannot', posix, () => {
  const plan = (available) => '{"latest":"9.9.9","current":"1.0.0","available":' + available + '}';
  const start = (available, npmExit) => {
    const { launcher, root } = fakeInstall('case "$*" in "update --check --json") echo \'' + plan(available) + '\';; *) echo "ran $* updated=$DOTWAY_UPDATED";; esac');
    const tools = path.join(root, 'tools');
    fs.mkdirSync(tools);
    fs.writeFileSync(path.join(tools, 'npm'), '#!/bin/sh\nif [ "$1" = root ]; then echo "' + path.join(root, 'node_modules') + '"; else echo "$*" > "' + root + '/npm.txt"; exit ' + npmExit + '; fi\n', { mode: 0o755 });
    const result = spawnSync(process.execPath, [launcher, 'up', '--server', 'https://x.test'], { encoding: 'utf8', env: { ...process.env, PATH: tools + path.delimiter + process.env.PATH } });
    const npm = fs.existsSync(root + '/npm.txt') ? fs.readFileSync(root + '/npm.txt', 'utf8') : '';
    fs.rmSync(root, { recursive: true });
    return { ...result, npm };
  };
  const updated = start(true, 0);
  assert.equal(updated.stdout, '  Updating Dotway to 9.9.9…\nran up --server https://x.test updated=1\n');
  assert.equal(updated.npm, 'install -g dotway@9.9.9 --no-fund --no-audit\n');
  const refused = start(true, 243);
  assert.match(refused.stdout, /ran up --server https:\/\/x\.test updated=\n$/);
  assert.equal(refused.status, 0);
  const newest = start(false, 0);
  assert.equal(newest.stdout, 'ran up --server https://x.test updated=\n');
  assert.equal(newest.npm, '');
});
