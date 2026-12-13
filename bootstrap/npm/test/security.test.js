'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {
  isPrivateAddress,
  redactText,
  validateHttpsTarget,
  validateRedirect,
  verifyChecksum
} = require('../lib/security');

test('rejects private and untrusted download targets', () => {
  assert.equal(isPrivateAddress('127.0.0.1'), true);
  assert.equal(isPrivateAddress('10.1.2.3'), true);
  assert.equal(isPrivateAddress('192.168.1.2'), true);
  assert.equal(isPrivateAddress('8.8.8.8'), false);
  assert.throws(() => validateHttpsTarget('http://go.dev/a', ['go.dev']), /HTTPS/);
  assert.throws(() => validateHttpsTarget('https://evil.example/a', ['go.dev']), /Untrusted/);
  assert.throws(() => validateHttpsTarget('https://127.0.0.1/a', ['127.0.0.1']), /Private/);
});

test('redirect validation is bounded and remains on trusted hosts', () => {
  const from = new URL('https://go.dev/dl/file.tar.gz');
  assert.equal(validateRedirect(from, 'https://dl.google.com/go/file.tar.gz', ['go.dev', 'dl.google.com'], 0, 3).hostname, 'dl.google.com');
  assert.throws(() => validateRedirect(from, 'https://evil.example/file', ['go.dev', 'dl.google.com'], 0, 3), /Untrusted/);
  assert.throws(() => validateRedirect(from, 'https://go.dev/again', ['go.dev'], 3, 3), /Too many redirects/);
});

test('checksum mismatch fails closed', async () => {
  const dir = fs.mkdtempSync(path.join(__dirname, '.tmp-dotway-checksum-'));
  const file = path.join(dir, 'archive.bin');
  fs.writeFileSync(file, 'not the official archive');
  await assert.rejects(() => verifyChecksum(file, '0'.repeat(64)), /Checksum mismatch/);
  fs.rmSync(dir, { recursive: true, force: true });
});

test('redacts tokens OTPs pairing secrets and private keys', () => {
  const raw = [
    'Authorization: Bearer abc.def.ghi',
    'password=hunter2 token=abc123 otp=999999 pairing_code=PAIRME',
    'verification code: ABCD-EFGH',
    '-----BEGIN PRIVATE KEY-----\nsecret\n-----END PRIVATE KEY-----' // gitleaks:allow synthetic redaction fixture
  ].join('\n');
  const safe = redactText(raw);
  assert.doesNotMatch(safe, /hunter2|abc123|999999|PAIRME|ABCD-EFGH|\nsecret\n/);
  assert.match(safe, /REDACTED/);
});
