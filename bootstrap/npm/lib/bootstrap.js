'use strict';

const fs = require('node:fs');
const readline = require('node:readline/promises');
const { stdin, stdout } = require('node:process');
const pkg = require('../package.json');
const { detectPlatform } = require('./platform');
const { SafeLog } = require('./log');
const {
  NATIVE_RELEASE,
  beginBinarySwap,
  commitBinarySwap,
  homePaths,
  isWindowsAdministrator,
  prepareNativeAgent,
  readInstallMetadata,
  rollbackBinarySwap,
  runNative,
  runNativeCapture,
  writeInstallMetadata
} = require('./installer');

const DEFAULT_SERVER = 'https://mcp.trydotway.com';
const COMMANDS = new Set(['install', 'enroll', 'status', 'diagnostics', 'uninstall', 'help']);

function parseArgs(argv) {
  const options = {
    command: null,
    dryRun: false,
    noAutostart: false,
    yes: false,
    server: process.env.DOTWAY_SERVER || DEFAULT_SERVER,
    help: false,
    version: false
  };
  for (let i = 0; i < argv.length; i += 1) {
    const value = argv[i];
    if (COMMANDS.has(value) && !options.command) {
      options.command = value;
      continue;
    }
    if (value === '--dry-run') options.dryRun = true;
    else if (value === '--no-autostart') options.noAutostart = true;
    else if (value === '--yes') options.yes = true;
    else if (value === '--help' || value === '-h') options.help = true;
    else if (value === '--version' || value === '-v') options.version = true;
    else if (value === '--server') {
      i += 1;
      if (!argv[i]) throw new Error('--server requires an HTTPS URL');
      options.server = argv[i];
    } else if (value.startsWith('--server=')) {
      options.server = value.slice('--server='.length);
    } else if (value.startsWith('-')) {
      throw new Error('Unknown option: ' + value);
    } else {
      throw new Error('Unknown command: ' + value);
    }
  }
  return options;
}

function helpText() {
  return [
    'Dotway npx bootstrap (one-shot installer; installed runtime is native Go)',
    '',
    'Usage:',
    '  npx dotway',
    '  npx dotway install [--dry-run] [--no-autostart]',
    '  npx dotway enroll [--server https://mcp.trydotway.com]',
    '  npx dotway status',
    '  npx dotway diagnostics',
    '  npx dotway uninstall [--dry-run]',
    '',
    'Options:',
    '  --dry-run         Show planned actions without changing native install/service state.',
    '  --no-autostart    Install the native Agent without configuring OS autostart.',
    '  --yes             Non-interactive approval for announced bootstrap actions.',
    '  --server URL       Select the Dotway Gateway origin (Portal supplies UAT when needed).',
    '  --help             Show this help.',
    '  --version          Show bootstrap package version.',
    '',
    'The bootstrap downloads a pinned native GitHub Release artifact and verifies exact size + SHA-256.',
    'It never downloads private Dotway source and never installs a Go compiler.',
    'Android is intentionally not supported through npx.'
  ].join('\n');
}

async function confirm(question) {
  if (!stdin.isTTY || !stdout.isTTY) return false;
  const rl = readline.createInterface({ input: stdin, output: stdout });
  try {
    const answer = (await rl.question(question + ' [y/N] ')).trim().toLowerCase();
    return answer === 'y' || answer === 'yes';
  } finally {
    rl.close();
  }
}

async function resolveAutostart(options, platform) {
  if (options.noAutostart) return false;
  if (options.yes) return true;
  if (options.dryRun) return true;
  if (!stdin.isTTY) {
    throw new Error('Non-interactive install must explicitly use --yes or --no-autostart. Dotway will not enable autostart silently.');
  }
  return confirm('Enable Start automatically for the native Dotway Agent using the ' + platform.os + ' user/service mechanism?');
}

function ensureHttpsServer(raw) {
  const url = new URL(raw);
  if (url.protocol !== 'https:') throw new Error('Dotway server must use HTTPS');
  if (url.username || url.password) throw new Error('Dotway server URL must not contain credentials');
  return url.origin;
}

async function install(options, platform, paths, log) {
  const autostart = await resolveAutostart(options, platform);
  const server = ensureHttpsServer(options.server);

  if (platform.os === 'windows' && autostart && !options.dryRun && !isWindowsAdministrator()) {
    throw new Error('Windows autostart uses the Dotway Windows Service and requires an elevated terminal. Re-run as Administrator or use --no-autostart. No install changes were made.');
  }

  log.step('Install plan: platform=' + platform.key + ', autostart=' + (autostart ? 'on' : 'off') + ', server=' + server);
  const prior = readInstallMetadata(paths);
  if (prior) {
    log.step('Existing Dotway bootstrap install detected; repair/upgrade will preserve enrollment identity and state.');
  }

  let release;
  let tx;
  let freshService = false;
  try {
    release = await prepareNativeAgent(platform, paths, log, { dryRun: options.dryRun });

    if (options.dryRun) {
      log.ok('Dry-run complete; no binary, service, identity, PATH, package manager, compiler, or system policy was changed.');
      printInstallSummary({ paths, log, autostart, server, release, dryRun: true });
      return;
    }

    tx = beginBinarySwap(release.output, paths.agent);
    log.ok((tx.hadExisting ? 'Repaired/upgraded' : 'Installed') + ' native Agent at ' + paths.agent);

    const nativeVersion = runNativeCapture(paths.agent, ['version']);
    if (nativeVersion.status !== 0) throw new Error('Installed native Agent did not pass version self-check');
    if (!nativeVersion.stdout.includes(release.version)) {
      throw new Error('Installed native Agent version does not match the pinned release manifest');
    }

    if (autostart) {
      const statusBefore = runNativeCapture(paths.agent, ['service', 'status']);
      freshService = statusBefore.status !== 0 || !/"installed"\s*:\s*true/i.test(statusBefore.stdout);
      log.step('Configuring explicit native autostart/service.');
      runNative(paths.agent, ['service', 'install', '--server', server]);
      runNative(paths.agent, ['service', 'start']);
      log.ok('Native Agent autostart/service is installed and started.');
    } else {
      log.ok('Autostart left off by explicit request.');
    }

    writeInstallMetadata(paths, {
      schema: 2,
      bootstrapPackage: pkg.version,
      installedAt: new Date().toISOString(),
      platform: platform.key,
      agentPath: paths.agent,
      nativeVersion: nativeVersion.stdout.trim(),
      releaseVersion: release.version,
      sourceCommit: release.sourceCommit,
      sourceTrust: release.trust,
      artifactURL: release.artifact.url,
      artifactSHA256: release.artifact.sha256,
      artifactBytes: release.artifact.size,
      server,
      autostart
    });
    commitBinarySwap(tx);
    log.ok('Install transaction committed.');
    printInstallSummary({ paths, log, autostart, server, release, dryRun: false });
  } catch (error) {
    log.error('Install failed; rolling back bootstrap-owned changes.');
    if (autostart && freshService && fs.existsSync(paths.agent)) {
      try { runNative(paths.agent, ['service', 'uninstall']); } catch {}
    }
    try { rollbackBinarySwap(tx); } catch {}
    throw error;
  } finally {
    if (release && release.staging) fs.rmSync(release.staging, { recursive: true, force: true });
  }
}

function printInstallSummary(info) {
  console.log('');
  console.log('Dotway bootstrap summary');
  console.log('  Native Agent: ' + (info.dryRun ? 'planned' : 'installed') + ' at ' + info.paths.agent);
  console.log('  Release: ' + info.release.version);
  console.log('  Release trust: ' + info.release.trust);
  console.log('  Start automatically: ' + (info.autostart ? 'On' : 'Off'));
  console.log('  Server: ' + info.server);
  console.log('  Enrollment identity: preserved on repair; not reset by install.');
  console.log('  Runtime dependency: native Go binary only; Node/npm is not used after bootstrap.');
  console.log('  Next action: npx dotway enroll --server ' + info.server);
  console.log('  Uninstall: npx dotway uninstall');
  console.log('  Safe install log: ' + info.log.path);
}

function status(paths) {
  const metadata = readInstallMetadata(paths);
  if (!fs.existsSync(paths.agent)) {
    console.log(JSON.stringify({
      product: 'Dotway',
      installed: false,
      agent_path: paths.agent,
      bootstrap_metadata: metadata || null
    }, null, 2));
    return;
  }
  runNative(paths.agent, ['status']);
  if (metadata) console.log('Bootstrap install metadata: ' + paths.installMeta);
}

function enroll(options, paths) {
  const server = ensureHttpsServer(options.server);
  runNative(paths.agent, ['enroll', '--server', server], { timeout: 12 * 60 * 1000 });
}

function diagnostics(paths) {
  const metadata = readInstallMetadata(paths);
  if (!fs.existsSync(paths.agent)) throw new Error('Dotway native Agent is not installed.');
  console.log('Dotway diagnostics');
  const cleanEnv = { ...process.env, PATH: '' };
  const checks = [
    ['version', ['version']],
    ['golden-contract', ['serve', '--verify-golden']],
    ['manifest', ['manifest']]
  ];
  for (const [name, args] of checks) {
    const result = runNativeCapture(paths.agent, args, cleanEnv);
    if (result.status !== 0) {
      throw new Error('Native no-Node probe failed: ' + name + ': ' + result.stderr.trim());
    }
    console.log('  ' + name + ': PASS');
  }
  console.log('  Node/npm-free native probe: PASS (PATH intentionally empty)');
  console.log('  Agent path: ' + paths.agent);
  if (metadata) {
    console.log('  Release: ' + (metadata.releaseVersion || metadata.nativeVersion || 'unknown'));
    console.log('  Autostart: ' + (metadata.autostart ? 'On' : 'Off'));
    console.log('  Server: ' + metadata.server);
  }
  runNative(paths.agent, ['status']);
}

function uninstall(options, paths, log) {
  const metadata = readInstallMetadata(paths);
  if (options.dryRun) {
    log.step('Would remove native Agent at ' + paths.agent + ' and its bootstrap metadata; enrollment identity/state would be preserved.');
    return;
  }
  if (fs.existsSync(paths.agent)) {
    try {
      const service = runNativeCapture(paths.agent, ['service', 'status']);
      if (service.status === 0 && /"installed"\s*:\s*true/i.test(service.stdout)) {
        log.step('Stopping/removing native autostart service before deleting the Agent binary.');
        try { runNative(paths.agent, ['service', 'stop']); } catch {}
        runNative(paths.agent, ['service', 'uninstall']);
      }
    } catch (error) {
      throw new Error('Unable to remove native service safely; Agent binary was left in place. ' + error.message);
    }
    fs.rmSync(paths.agent, { force: true });
    log.ok('Removed native Agent at ' + paths.agent);
  }
  if (metadata && metadata.toolchainOwned) {
    log.warn('A legacy development bootstrap may have installed a private Go toolchain. It is retained rather than deleting a path not owned by this release.');
  }
  fs.rmSync(paths.installMeta, { force: true });
  log.ok('Dotway bootstrap metadata removed. Enrollment identity/state and safe logs were preserved.');
  console.log('Reinstall path: npx dotway install');
}

async function interactive(options, platform, paths, log) {
  if (!stdin.isTTY) {
    throw new Error('Interactive bootstrap requires a terminal. Use an explicit command such as "npx dotway install --no-autostart".');
  }
  console.log('Dotway downloads a verified native Go Agent. Node/npm is used only for this one-shot bootstrap.');
  const proceed = await confirm('Install or repair Dotway now?');
  if (!proceed) {
    console.log('No changes made.');
    return;
  }
  await install(options, platform, paths, log);
  if (options.dryRun) return;
  const doEnroll = await confirm('Run the normal signed Dotway enrollment flow now?');
  if (doEnroll) enroll(options, paths);
}

async function run(argv) {
  const options = parseArgs(argv);
  if (options.version) {
    console.log(pkg.version);
    return;
  }
  if (options.help || options.command === 'help') {
    console.log(helpText());
    return;
  }

  const platform = detectPlatform();
  const paths = homePaths(platform);
  const log = new SafeLog(paths.home);
  log.step('Dotway bootstrap ' + pkg.version + ' started on ' + platform.key);

  const command = options.command || 'interactive';
  if (command === 'interactive') await interactive(options, platform, paths, log);
  else if (command === 'install') await install(options, platform, paths, log);
  else if (command === 'enroll') enroll(options, paths);
  else if (command === 'status') status(paths);
  else if (command === 'diagnostics') diagnostics(paths);
  else if (command === 'uninstall') uninstall(options, paths, log);
}

module.exports = {
  DEFAULT_SERVER,
  ensureHttpsServer,
  helpText,
  install,
  parseArgs,
  resolveAutostart,
  run
};
