#!/usr/bin/env node
// Launcher for the pixclia binary, so `npx -y pixclia ...` works anywhere
// Node runs (MCP clients typically start servers this way).
//
// On first use it downloads the release binary matching this package's
// version for the current OS and CPU, checks it against the release's
// checksums.txt, and caches it. Then it runs the binary with stdio passed
// through untouched: stdout may carry MCP JSON-RPC, so this launcher only
// ever writes to stderr.
//
// Environment:
//   PIXCLIA_BIN           use this pixclia binary instead of downloading
//   PIXCLIA_CACHE_DIR     where downloaded binaries are kept
//   PIXCLIA_DOWNLOAD_URL  base URL of the release files (a mirror)
'use strict';

const crypto = require('crypto');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawn } = require('child_process');
const { version } = require('../package.json');

const REPO = 'lostsh/pixclia';

function fail(msg) {
  process.stderr.write(`pixclia (npm): ${msg}\n`);
  process.exit(1);
}

function asset() {
  const plat = { linux: 'linux', darwin: 'darwin', freebsd: 'freebsd', win32: 'windows' }[process.platform];
  const arch = { x64: 'amd64', arm64: 'arm64' }[process.arch];
  if (!plat || !arch) {
    fail(`no prebuilt binary for ${process.platform}/${process.arch}; build from source: go install github.com/${REPO}@latest`);
  }
  return `pixclia_${plat}_${arch}${plat === 'windows' ? '.exe' : ''}`;
}

function cacheDir() {
  if (process.env.PIXCLIA_CACHE_DIR) return process.env.PIXCLIA_CACHE_DIR;
  const root = process.platform === 'win32'
    ? process.env.LOCALAPPDATA || path.join(os.homedir(), 'AppData', 'Local')
    : process.env.XDG_CACHE_HOME || path.join(os.homedir(), '.cache');
  return path.join(root, 'pixclia', `v${version}`);
}

async function download(url) {
  const res = await fetch(url, { redirect: 'follow' });
  if (!res.ok) throw new Error(`${url}: HTTP ${res.status}`);
  return Buffer.from(await res.arrayBuffer());
}

async function ensureBinary() {
  if (process.env.PIXCLIA_BIN) return process.env.PIXCLIA_BIN;
  const name = asset();
  const dir = cacheDir();
  const bin = path.join(dir, name);
  if (fs.existsSync(bin)) return bin;

  const base = process.env.PIXCLIA_DOWNLOAD_URL || `https://github.com/${REPO}/releases/download/v${version}`;
  process.stderr.write(`pixclia (npm): downloading ${name} v${version}...\n`);
  let data, sums;
  try {
    [data, sums] = await Promise.all([download(`${base}/${name}`), download(`${base}/checksums.txt`)]);
  } catch (err) {
    fail(`download failed: ${err.message}`);
  }
  const line = sums.toString('utf8').split('\n').find((l) => l.trim().split(/\s+/)[1] === name);
  if (!line) fail(`${name} is not listed in checksums.txt`);
  const want = line.trim().split(/\s+/)[0];
  const got = crypto.createHash('sha256').update(data).digest('hex');
  if (got !== want) fail(`checksum mismatch for ${name}`);

  // Write to a temporary name and rename, so concurrent first runs never
  // execute a half-written file.
  fs.mkdirSync(dir, { recursive: true });
  const tmp = `${bin}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, data, { mode: 0o755 });
  fs.renameSync(tmp, bin);
  return bin;
}

ensureBinary().then((bin) => {
  const child = spawn(bin, process.argv.slice(2), { stdio: 'inherit', windowsHide: true });
  for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) {
    process.on(sig, () => child.kill(sig));
  }
  child.on('error', (err) => fail(`cannot run ${bin}: ${err.message}`));
  child.on('exit', (code, signal) => {
    if (signal) process.kill(process.pid, signal);
    else process.exit(code === null ? 1 : code);
  });
});
