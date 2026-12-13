'use strict';

const fs = require('node:fs');
const path = require('node:path');
const { redactText } = require('./security');

function compactTimestamp(value = new Date()) {
  return value.toISOString().replace(/[-:]/g, '').replace(/\.\d{3}Z$/, 'Z');
}

class SafeLog {
  constructor(home, options = {}) {
    this.home = home;
    const logs = path.join(home, 'logs');
    fs.mkdirSync(logs, { recursive: true, mode: 0o700 });
    this.path = options.path || path.join(logs, 'bootstrap-' + compactTimestamp() + '.log');
    fs.writeFileSync(this.path, '', { mode: 0o600 });
  }

  write(level, message, extra = '') {
    const safe = redactText([message, extra].filter(Boolean).join(' '));
    const line = `${new Date().toISOString()} [${level}] ${safe}`;
    fs.appendFileSync(this.path, line + '\n', { encoding: 'utf8' });
    if (level === 'ERROR') {
      console.error(safe);
    } else {
      console.log(safe);
    }
  }

  step(message, extra) { this.write('STEP', message, extra); }
  ok(message, extra) { this.write('OK', message, extra); }
  warn(message, extra) { this.write('WARN', message, extra); }
  error(message, extra) { this.write('ERROR', message, extra); }
}

module.exports = { SafeLog, compactTimestamp };
