'use strict';

const crypto = require('node:crypto');
const dns = require('node:dns').promises;
const fs = require('node:fs');
const https = require('node:https');
const net = require('node:net');
const path = require('node:path');

function isPrivateAddress(address) {
  const version = net.isIP(address);
  if (version === 4) {
    const p = address.split('.').map(Number);
    return p[0] === 10 ||
      p[0] === 127 ||
      (p[0] === 169 && p[1] === 254) ||
      (p[0] === 172 && p[1] >= 16 && p[1] <= 31) ||
      (p[0] === 192 && p[1] === 168) ||
      p[0] === 0 ||
      p[0] >= 224;
  }
  if (version === 6) {
    const value = address.toLowerCase();
    return value === '::' ||
      value === '::1' ||
      value.startsWith('fc') ||
      value.startsWith('fd') ||
      value.startsWith('fe8') ||
      value.startsWith('fe9') ||
      value.startsWith('fea') ||
      value.startsWith('feb');
  }
  return false;
}

function validateHttpsTarget(raw, allowedHosts) {
  let target;
  try {
    target = new URL(raw);
  } catch {
    throw new Error('Invalid download URL');
  }
  if (target.protocol !== 'https:') {
    throw new Error('Downloads require HTTPS');
  }
  if (target.username || target.password) {
    throw new Error('Credential-bearing download URLs are forbidden');
  }
  const host = target.hostname.toLowerCase();
  const allowed = new Set((allowedHosts || []).map((item) => String(item).toLowerCase()));
  if (!allowed.has(host)) {
    throw new Error(`Untrusted download host: ${host}`);
  }
  if (net.isIP(host) && isPrivateAddress(host)) {
    throw new Error(`Private download address is forbidden: ${host}`);
  }
  return target;
}

async function resolvePublicHost(hostname, lookup = dns.lookup) {
  const resolved = await lookup(hostname, { all: true, verbatim: true });
  const items = Array.isArray(resolved) ? resolved : [resolved];
  if (!items.length) {
    throw new Error(`Download host did not resolve: ${hostname}`);
  }
  for (const item of items) {
    if (!item || !item.address || isPrivateAddress(item.address)) {
      throw new Error(`Download host resolved to a private or invalid address: ${hostname}`);
    }
  }
  return items;
}

function validateRedirect(from, location, allowedHosts, redirects, maxRedirects) {
  if (redirects >= maxRedirects) {
    throw new Error(`Too many redirects (max ${maxRedirects})`);
  }
  const next = new URL(location, from);
  return validateHttpsTarget(next.toString(), allowedHosts);
}

function sha256File(filename) {
  return new Promise((resolve, reject) => {
    const hash = crypto.createHash('sha256');
    const stream = fs.createReadStream(filename);
    stream.on('error', reject);
    stream.on('data', (chunk) => hash.update(chunk));
    stream.on('end', () => resolve(hash.digest('hex')));
  });
}

async function verifyChecksum(filename, expected) {
  const actual = await sha256File(filename);
  if (actual.toLowerCase() !== String(expected).toLowerCase()) {
    throw new Error(`Checksum mismatch: expected ${expected}, got ${actual}`);
  }
  return actual;
}

async function downloadVerified(rawUrl, destination, options = {}) {
  const allowedHosts = options.allowedHosts || [];
  const maxRedirects = options.maxRedirects ?? 3;
  const timeoutMs = options.timeoutMs ?? 15000;
  const totalTimeoutMs = options.totalTimeoutMs ?? 180000;
  const startedAt = Date.now();
  const maxSize = options.maxSize ?? 200 * 1024 * 1024;
  const expectedSize = options.expectedSize;
  const expectedSha256 = options.expectedSha256;
  if (!expectedSha256 || !/^[a-f0-9]{64}$/i.test(expectedSha256)) {
    throw new Error('A pinned SHA-256 is required');
  }
  fs.mkdirSync(path.dirname(destination), { recursive: true, mode: 0o700 });

  async function fetchOne(target, redirects) {
    target = validateHttpsTarget(target.toString(), allowedHosts);
    const elapsed = Date.now() - startedAt;
    if (elapsed >= totalTimeoutMs) {
      throw new Error(`Download exceeded total timeout of ${totalTimeoutMs}ms`);
    }
    await resolvePublicHost(target.hostname, options.lookup || dns.lookup);
    return new Promise((resolve, reject) => {
      const request = https.get(target, {
        timeout: timeoutMs,
        headers: { 'User-Agent': 'Dotway-Bootstrap/0.0.0-dev' }
      }, (response) => {
        const status = response.statusCode || 0;
        if (status >= 300 && status < 400 && response.headers.location) {
          response.resume();
          let next;
          try {
            next = validateRedirect(target, response.headers.location, allowedHosts, redirects, maxRedirects);
          } catch (error) {
            reject(error);
            return;
          }
          resolve(fetchOne(next, redirects + 1));
          return;
        }
        if (status !== 200) {
          response.resume();
          reject(new Error(`Unexpected download HTTP status: ${status}`));
          return;
        }
        const declared = Number(response.headers['content-length'] || 0);
        if (declared && declared > maxSize) {
          response.resume();
          reject(new Error(`Download exceeds maximum size: ${declared}`));
          return;
        }
        if (expectedSize && declared && declared !== expectedSize) {
          response.resume();
          reject(new Error(`Unexpected download size: expected ${expectedSize}, got ${declared}`));
          return;
        }
        const contentType = String(response.headers['content-type'] || '').split(';')[0].trim().toLowerCase();
        const allowedTypes = new Set([
          '',
          'application/octet-stream',
          'application/x-gzip',
          'application/gzip',
          'application/zip',
          'application/x-zip-compressed'
        ]);
        if (!allowedTypes.has(contentType)) {
          response.resume();
          reject(new Error(`Unexpected download content type: ${contentType}`));
          return;
        }
        const temp = destination + '.part-' + process.pid;
        const out = fs.createWriteStream(temp, { flags: 'wx', mode: 0o600 });
        let bytes = 0;
        let settled = false;
        const fail = (error) => {
          if (settled) return;
          settled = true;
          out.destroy();
          fs.rmSync(temp, { force: true });
          reject(error);
        };
        response.on('data', (chunk) => {
          bytes += chunk.length;
          if (bytes > maxSize) {
            response.destroy(new Error('Download exceeded maximum size'));
          }
        });
        response.on('error', fail);
        out.on('error', fail);
        out.on('finish', async () => {
          if (settled) return;
          try {
            if (expectedSize && bytes !== expectedSize) {
              throw new Error(`Unexpected download size: expected ${expectedSize}, got ${bytes}`);
            }
            const checksum = await verifyChecksum(temp, expectedSha256);
            fs.renameSync(temp, destination);
            settled = true;
            resolve({ bytes, checksum, url: target.toString() });
          } catch (error) {
            fail(error);
          }
        });
        response.pipe(out);
      });
      const remainingMs = Math.max(1, totalTimeoutMs - (Date.now() - startedAt));
      const totalTimer = setTimeout(() => {
        request.destroy(new Error(`Download exceeded total timeout of ${totalTimeoutMs}ms`));
      }, remainingMs);
      totalTimer.unref?.();
      request.on('close', () => clearTimeout(totalTimer));
      request.on('timeout', () => request.destroy(new Error(`Download timed out after ${timeoutMs}ms of inactivity`)));
      request.on('error', reject);
    });
  }

  return fetchOne(validateHttpsTarget(rawUrl, allowedHosts), 0);
}

function redactText(input) {
  let text = String(input ?? '');
  text = text.replace(/-----BEGIN [^-]*PRIVATE KEY-----[\s\S]*?-----END [^-]*PRIVATE KEY-----/gi, '[REDACTED_PRIVATE_KEY]');
  text = text.replace(/\bBearer\s+[A-Za-z0-9._~+/=-]+/gi, 'Bearer [REDACTED]');
  text = text.replace(/((?:password|passwd|otp|token|access[_-]?token|refresh[_-]?token|pairing(?:[_-]?code)?|client[_-]?secret|private[_-]?key)\s*[:=]\s*)([^\s&,;]+)/gi, '$1[REDACTED]');
  text = text.replace(/(verification\s+code\s*:\s*)([^\s]+)/gi, '$1[REDACTED]');
  return text;
}

module.exports = {
  downloadVerified,
  isPrivateAddress,
  redactText,
  resolvePublicHost,
  sha256File,
  validateHttpsTarget,
  validateRedirect,
  verifyChecksum
};
