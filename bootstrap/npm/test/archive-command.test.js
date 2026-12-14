'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { archiveCommand } = require('../lib/installer');

test('Windows ZIP operations select system bsdtar even when Git Bash is first on PATH', () => {
  const win = {os:'windows'};
  const env = {SystemRoot:'C:\\Windows', PATH:'C:\\Program Files\\Git\\usr\\bin;C:\\Windows\\System32'};
  assert.equal(archiveCommand(win, env), 'C:\\Windows\\System32\\tar.exe');
  assert.equal(archiveCommand(win, {WINDIR:'D:\\Windows\\'}), 'D:\\Windows\\System32\\tar.exe');
  assert.throws(() => archiveCommand(win, {}), /absolute Windows/);
  assert.throws(() => archiveCommand(win, {SystemRoot:'..\\tmp'}), /absolute Windows/);
  for (const os of ['darwin','linux']) assert.equal(archiveCommand({os}, {}), 'tar');
});
