'use strict';

const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const { downloadVerified } = require('./security');

const NATIVE_RELEASE = require('../manifest/native-release.json');

function homePaths(platform, explicitHome) {
  const home = path.resolve(explicitHome || process.env.DOTWAY_HOME || path.join(os.homedir(), '.dotway'));
  const exe = platform.exe || '';
  return {
    home,
    binDir: path.join(home, 'bin'),
    agent: path.join(home, 'bin', 'dotway-agent' + exe),
    logsDir: path.join(home, 'logs'),
    installMeta: path.join(home, 'install.json')
  };
}

function runCapture(command, args = [], options = {}) {
  const result = spawnSync(command, args, {
    cwd: options.cwd,
    env: options.env || process.env,
    encoding: 'utf8',
    windowsHide: true,
    timeout: options.timeout || 20000
  });
  return {
    status: result.status,
    error: result.error,
    stdout: result.stdout || '',
    stderr: result.stderr || ''
  };
}

function runChecked(command, args = [], options = {}) {
  const result = spawnSync(command, args, {
    cwd: options.cwd,
    env: options.env || process.env,
    stdio: options.stdio || 'inherit',
    encoding: options.stdio === 'pipe' ? 'utf8' : undefined,
    windowsHide: true,
    timeout: options.timeout || 10 * 60 * 1000
  });
  if (result.error) throw result.error;
  if (result.status !== 0) {
    const detail = result.stderr ? ': ' + String(result.stderr).trim() : '';
    throw new Error('Command failed (' + result.status + '): ' + path.basename(command) + ' ' + args.join(' ') + detail);
  }
  return result;
}

function safeArchiveEntry(raw) {
  const entry = String(raw || '').trim().replace(/\\/g, '/').replace(/^\.\//, '');
  if (!entry || entry.startsWith('/') || /^[A-Za-z]:/.test(entry)) return null;
  const parts = entry.split('/');
  if (parts.some((part) => part === '..' || part === '')) return null;
  return entry;
}

function validateNativeRelease(manifest, platform) {
  if (!manifest || manifest.schema !== 1) throw new Error('Unsupported Dotway native release manifest');
  if (!manifest.enabled) {
    throw new Error('Native release is not yet approved for public bootstrap. Check the official Download page for published packages and their actual signing status.');
  }
  if (!/^\d+\.\d+\.\d+(?:-(?:rc\.\d+|dev))?$/.test(String(manifest.version || ''))) {
    throw new Error('Native release manifest has an invalid version');
  }
  if (!/^[a-f0-9]{40}$/i.test(String(manifest.sourceCommit || ''))) {
    throw new Error('Native release manifest is missing the exact source commit');
  }
  if (!Array.isArray(manifest.allowedHosts) || manifest.allowedHosts.length < 1) {
    throw new Error('Native release manifest has no trusted download hosts');
  }
  const artifact = manifest.artifacts && manifest.artifacts[platform.key];
  if (!artifact) throw new Error('No approved Dotway native artifact for ' + platform.key);
  if (!/^https:\/\//.test(String(artifact.url || ''))) throw new Error('Native artifact URL must use HTTPS');
  if (!/^[a-f0-9]{64}$/i.test(String(artifact.sha256 || ''))) throw new Error('Native artifact is missing a pinned SHA-256');
  if (!Number.isSafeInteger(artifact.size) || artifact.size <= 0 || artifact.size > 250 * 1024 * 1024) {
    throw new Error('Native artifact size is invalid');
  }
  const expectedFormat = platform.os === 'windows' ? 'zip' : 'tar.gz';
  if (artifact.format !== expectedFormat) throw new Error('Unexpected archive format for ' + platform.key);
  const entry = safeArchiveEntry(artifact.entry);
  if (!entry || entry !== artifact.entry) throw new Error('Native artifact entry path is unsafe');
  return { ...artifact, entry };
}

function archiveCommand(platform, env = process.env) {
  if (platform.os !== 'windows') return 'tar';
  // Git Bash may put GNU tar ahead of Windows bsdtar. It treats drive letters
  // as remote hosts and cannot inspect the ZIP distributed for this platform.
  const root = env.SystemRoot || env.WINDIR;
  if (!root || !/^[A-Za-z]:[\\/]/.test(root)) {
    throw new Error('An absolute Windows system directory is required to inspect the Agent ZIP');
  }
  return path.win32.join(root, 'System32', 'tar.exe');
}

function archiveList(platform, archive) {
  const command = archiveCommand(platform);
  const args = platform.os === 'windows' ? ['-tf', archive] : ['-tzf', archive];
  const result = runCapture(command, args, { timeout: 30000 });
  if (result.error || result.status !== 0) {
    throw new Error('Unable to inspect Dotway native release archive');
  }
  return result.stdout.split(/\r?\n/).filter(Boolean);
}

function extractNativeArchive(platform, archive, destination, artifact) {
  const entries = archiveList(platform, archive);
  if (!entries.length) throw new Error('Dotway native release archive is empty');
  const normalized = entries.map(safeArchiveEntry);
  if (normalized.some((entry) => !entry)) throw new Error('Dotway native release archive contains an unsafe path');
  if (!normalized.includes(artifact.entry)) throw new Error('Dotway native release archive does not contain the expected Agent');
  fs.mkdirSync(destination, { recursive: true, mode: 0o700 });
  const command = archiveCommand(platform);
  const args = platform.os === 'windows' ? ['-xf', archive, '-C', destination] : ['-xzf', archive, '-C', destination];
  runChecked(command, args, { timeout: 120000 });
  const expected = path.join(destination, ...artifact.entry.split('/'));
  const stat = fs.lstatSync(expected);
  if (!stat.isFile() || stat.isSymbolicLink()) throw new Error('Extracted Dotway Agent is not a regular file');
  return expected;
}

async function prepareNativeAgent(platform, paths, log, options = {}) {
  const manifest = options.manifest || NATIVE_RELEASE;
  if (options.dryRun && !manifest.enabled) {
    log.warn('Native release gate is still disabled; dry-run will not download or install anything.');
    return {
      staging: null,
      output: null,
      version: manifest.version || 'pending',
      sourceCommit: manifest.sourceCommit || '',
      trust: 'release-gate-pending',
      artifact: null
    };
  }
  const artifact = validateNativeRelease(manifest, platform);
  if (options.dryRun) {
    log.step('Would download verified Dotway ' + manifest.version + ' artifact for ' + platform.key);
    return {
      staging: null,
      output: null,
      version: manifest.version,
      sourceCommit: manifest.sourceCommit,
      trust: 'pinned-public-github-release',
      artifact
    };
  }

  fs.mkdirSync(paths.home, { recursive: true, mode: 0o700 });
  const staging = fs.mkdtempSync(path.join(paths.home, '.native-release-'));
  const archive = path.join(staging, artifact.format === 'zip' ? 'dotway-release.zip' : 'dotway-release.tar.gz');
  try {
    log.step('Downloading Dotway ' + manifest.version + ' from the pinned public release');
    const result = await (options.downloadFn || downloadVerified)(artifact.url, archive, {
      allowedHosts: manifest.allowedHosts,
      expectedSha256: artifact.sha256,
      expectedSize: artifact.size,
      maxSize: 250 * 1024 * 1024,
      maxRedirects: 4,
      timeoutMs: 20000,
      totalTimeoutMs: 180000
    });
    log.ok('Verified release archive SHA-256 ' + result.checksum);
    const extractRoot = path.join(staging, 'extract');
    const extracted = (options.extractFn || extractNativeArchive)(platform, archive, extractRoot, artifact);
    const output = path.join(staging, 'dotway-agent' + (platform.exe || ''));
    fs.copyFileSync(extracted, output);
    if (platform.os !== 'windows') fs.chmodSync(output, 0o755);
    return {
      staging,
      output,
      version: manifest.version,
      sourceCommit: manifest.sourceCommit,
      trust: 'pinned-public-github-release',
      artifact,
      checksum: result.checksum,
      bytes: result.bytes
    };
  } catch (error) {
    fs.rmSync(staging, { recursive: true, force: true });
    throw error;
  }
}

function beginBinarySwap(stagedBinary, target) {
  fs.mkdirSync(path.dirname(target), { recursive: true, mode: 0o700 });
  const backup = target + '.backup-' + process.pid;
  const hadExisting = fs.existsSync(target);
  if (fs.existsSync(backup)) fs.rmSync(backup, { force: true });
  if (hadExisting) fs.renameSync(target, backup);
  try {
    fs.renameSync(stagedBinary, target);
    if (process.platform !== 'win32') fs.chmodSync(target, 0o755);
  } catch (error) {
    if (hadExisting && fs.existsSync(backup)) fs.renameSync(backup, target);
    throw error;
  }
  return { target, backup, hadExisting };
}

function rollbackBinarySwap(tx) {
  if (!tx) return;
  if (fs.existsSync(tx.target)) fs.rmSync(tx.target, { force: true });
  if (tx.hadExisting && fs.existsSync(tx.backup)) fs.renameSync(tx.backup, tx.target);
}

function commitBinarySwap(tx) {
  if (tx && tx.hadExisting && fs.existsSync(tx.backup)) fs.rmSync(tx.backup, { force: true });
}

function writeInstallMetadata(paths, value) {
  fs.mkdirSync(paths.home, { recursive: true, mode: 0o700 });
  const temp = paths.installMeta + '.tmp-' + process.pid;
  fs.writeFileSync(temp, JSON.stringify(value, null, 2) + '\n', { mode: 0o600 });
  fs.renameSync(temp, paths.installMeta);
  if (process.platform !== 'win32') fs.chmodSync(paths.installMeta, 0o600);
}

function readInstallMetadata(paths) {
  try {
    return JSON.parse(fs.readFileSync(paths.installMeta, 'utf8'));
  } catch {
    return null;
  }
}

function runNative(agent, args, options = {}) {
  if (!fs.existsSync(agent)) throw new Error('Dotway native Agent is not installed at ' + agent);
  return runChecked(agent, args, {
    env: options.env || process.env,
    stdio: options.stdio || 'inherit',
    timeout: options.timeout || 120000
  });
}

function runNativeCapture(agent, args, env) {
  if (!fs.existsSync(agent)) throw new Error('Dotway native Agent is not installed at ' + agent);
  return runCapture(agent, args, { env: env || process.env, timeout: 120000 });
}

function isWindowsAdministrator() {
  if (process.platform !== 'win32') return true;
  const script = [
    '$p=[Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent();',
    '$p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)'
  ].join('');
  const result = runCapture('powershell.exe', ['-NoProfile', '-NonInteractive', '-Command', script], { timeout: 10000 });
  return !result.error && result.status === 0 && /true/i.test(result.stdout);
}

module.exports = {
  NATIVE_RELEASE,
  archiveCommand,
  beginBinarySwap,
  commitBinarySwap,
  extractNativeArchive,
  homePaths,
  isWindowsAdministrator,
  prepareNativeAgent,
  readInstallMetadata,
  rollbackBinarySwap,
  runCapture,
  runChecked,
  runNative,
  runNativeCapture,
  safeArchiveEntry,
  validateNativeRelease,
  writeInstallMetadata
};
