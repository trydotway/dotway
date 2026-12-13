'use strict';

const os = require('node:os');

const SUPPORTED = new Map([
  ['linux:x64', { os: 'linux', arch: 'amd64', key: 'linux-amd64', exe: '' }],
  ['linux:arm64', { os: 'linux', arch: 'arm64', key: 'linux-arm64', exe: '' }],
  ['darwin:x64', { os: 'darwin', arch: 'amd64', key: 'darwin-amd64', exe: '' }],
  ['darwin:arm64', { os: 'darwin', arch: 'arm64', key: 'darwin-arm64', exe: '' }],
  ['win32:x64', { os: 'windows', arch: 'amd64', key: 'windows-amd64', exe: '.exe' }],
  ['win32:arm64', { os: 'windows', arch: 'arm64', key: 'windows-arm64', exe: '.exe' }]
]);

function detectPlatform(input = {}) {
  const platform = input.platform || os.platform();
  const arch = input.arch || os.arch();
  const env = input.env || process.env;
  if (platform === 'android' || env.ANDROID_ROOT || env.ANDROID_DATA) {
    throw new Error('Android is not installed through npx. Use the native Dotway Android app.');
  }
  const value = SUPPORTED.get(platform + ':' + arch);
  if (!value) {
    throw new Error(`Unsupported bootstrap platform: ${platform}/${arch}. Supported: Windows x64/arm64, Linux x64/arm64, macOS amd64/arm64.`);
  }
  return { ...value, nodePlatform: platform, nodeArch: arch };
}

module.exports = { detectPlatform, SUPPORTED };
