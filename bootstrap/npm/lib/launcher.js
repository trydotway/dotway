'use strict';

// The dotway command itself is a native program. This launcher finds the copy
// npm installed for this computer and hands over the terminal. It downloads
// nothing and has no install script.

const fs = require('node:fs');
const path = require('node:path');
const { spawn, spawnSync } = require('node:child_process');
const { text } = require('./text');

const VERSION = require('../package.json').version;
const SUPPORTED = new Set(['linux-x64', 'linux-arm64', 'darwin-x64', 'darwin-arm64', 'win32-x64', 'win32-arm64']);

function platformPackage(platform = process.platform, arch = process.arch) {
  const key = platform + '-' + arch;
  return SUPPORTED.has(key) ? '@trydotway/cli-' + key : null;
}

function findBinary(options = {}) {
  const platform = options.platform || process.platform;
  const name = platformPackage(platform, options.arch || process.arch);
  if (!name) {
    throw new Error(text('unsupported', platform + '-' + (options.arch || process.arch)));
  }
  const resolve = options.resolve || require.resolve;
  try {
    return resolve(name + '/bin/dotway' + (platform === 'win32' ? '.exe' : ''));
  } catch {
    throw new Error(text('missing', name, 'npm install -g dotway@' + VERSION + ' --include=optional'));
  }
}

function start(binary, args, onExit) {
  // argv0 keeps the name "dotway" in help and process lists.
  const child = spawn(binary, args, { stdio: 'inherit', argv0: 'dotway', windowsHide: false });
  // Ctrl+C reaches both processes. The native program decides what it means,
  // so the launcher only waits. Other signals are sent to this process alone.
  const handlers = {
    SIGINT: () => {},
    SIGTERM: () => child.kill('SIGTERM'),
    SIGHUP: () => child.kill('SIGHUP')
  };
  for (const [signal, handler] of Object.entries(handlers)) process.on(signal, handler);
  let finished = false;
  const finish = (error, code, signal) => {
    if (finished) return;
    finished = true;
    for (const [name, handler] of Object.entries(handlers)) process.removeListener(name, handler);
    onExit(error, code, signal);
  };
  child.on('error', (error) => finish(error));
  child.on('exit', (code, signal) => finish(null, code, signal));
}

function run(binary, args) {
  start(binary, args, (error, code, signal) => {
    if (error && error.code === 'EACCES' && makeExecutable(binary)) {
      run(binary, args);
      return;
    }
    if (error) {
      fail(text('cannotStart', binary, error.message));
      return;
    }
    if (signal) {
      process.kill(process.pid, signal);
      return;
    }
    process.exitCode = code;
  });
}

// Some package managers drop the executable bit.
function makeExecutable(binary) {
  try {
    if (fs.statSync(binary).mode & 0o100) return false;
    fs.chmodSync(binary, 0o755);
    return true;
  } catch {
    return false;
  }
}

function fail(message) {
  console.error('dotway: ' + message);
  process.exitCode = 1;
}

// npm is a script on Windows, which only a shell can start. Every argument is
// a constant or a version that was checked first.
function npm(args, options) {
  return spawnSync('npm', args, { shell: process.platform === 'win32', windowsHide: true, ...options });
}

function installedGlobally(options = {}) {
  const result = (options.npm || npm)(['root', '-g'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] });
  const root = result.status === 0 ? String(result.stdout).trim() : '';
  if (!root) return false;
  try {
    const real = options.realpath || fs.realpathSync;
    return real(path.join(root, 'dotway')) === real(options.home || path.join(__dirname, '..'));
  } catch {
    return false;
  }
}

function parsePlan(raw) {
  let plan;
  try {
    plan = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!plan || typeof plan.latest !== 'string' || !/^\d+\.\d+\.\d+(-rc\.\d+)?$/.test(plan.latest)) return null;
  return plan;
}

// "dotway up" from an npm -g installation updates that installation first, so
// it always ends on the newest version. It never stands in the way: without
// network or without the rights to write there, the installed version runs.
// npx needs none of this, because it names the version itself.
function updateBeforeUp(binary, args) {
  const checked = spawnSync(binary, ['update', '--check', '--json'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], windowsHide: true, argv0: 'dotway', timeout: 4000 });
  const plan = checked.status === 0 ? parsePlan(checked.stdout) : null;
  if (!plan || !plan.available || !installedGlobally()) return false;
  console.log('  ' + text('updating', plan.latest));
  const installed = npm(['install', '-g', 'dotway@' + plan.latest, '--no-fund', '--no-audit'], { stdio: 'ignore' });
  if (installed.status !== 0) return false;
  // The files on disk are the new version now; this process is still the old.
  const next = spawnSync(process.execPath, [path.join(__dirname, '..', 'bin', 'dotway.js'), ...args], { stdio: 'inherit', env: { ...process.env, DOTWAY_UPDATED: '1' } });
  process.exitCode = next.status === null ? 1 : next.status;
  return true;
}

function wantsUpdate(args, env = process.env, home = __dirname) {
  return ['up', 'connect', 'start', 'install'].includes(args[0]) && !args.some((arg) => /^--?json\b/.test(arg)) &&
    !env.DOTWAY_UPDATED && !home.split(path.sep).includes('_npx');
}

// Windows cannot replace a program that is running. So this process, not the
// native one, runs npm. The background Agent uses its own copy and keeps
// working until the new version has proven that it connects.
function update(binary) {
  const checked = spawnSync(binary, ['update', '--check', '--json'], { encoding: 'utf8', stdio: ['inherit', 'pipe', 'inherit'], windowsHide: true, argv0: 'dotway' });
  const plan = checked.status === 0 ? parsePlan(checked.stdout) : null;
  if (!plan) {
    process.exitCode = checked.status || 1;
    return;
  }
  if (!plan.available) {
    run(binary, ['update', '--check']);
    return;
  }
  const wanted = 'dotway@' + plan.latest;
  if (!installedGlobally()) {
    console.log('  ' + text('available', plan.latest, plan.current));
    console.log('  ' + text('otherInstall', 'npm install -g ' + wanted + ' && dotway up'));
    return;
  }
  console.log('  ' + text('available', plan.latest, plan.current));
  const installed = npm(['install', '-g', wanted, '--no-fund', '--no-audit'], { stdio: 'inherit' });
  if (installed.status !== 0) {
    fail(text('npmFailed', 'npm install -g ' + wanted, 'dotway up'));
    return;
  }
  // The files on disk are the new version now; this process is still the old.
  const next = spawnSync(process.execPath, [path.join(__dirname, '..', 'bin', 'dotway.js'), '__after-update'], { stdio: 'inherit' });
  process.exitCode = next.status === null ? 1 : next.status;
}

function main(args) {
  let binary;
  try {
    binary = findBinary();
  } catch (error) {
    fail(error.message);
    return;
  }
  if (args.length === 1 && args[0] === 'update') update(binary);
  else if (!wantsUpdate(args) || !updateBeforeUp(binary, args)) run(binary, args);
}

module.exports = { VERSION, findBinary, installedGlobally, main, parsePlan, platformPackage, wantsUpdate };
