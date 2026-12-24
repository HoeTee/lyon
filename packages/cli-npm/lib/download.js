'use strict';

const crypto = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const https = require('node:https');
const os = require('node:os');
const path = require('node:path');

const REPO = 'HoeTee/lyon';

function resolveTarget(platform = process.platform, arch = process.arch) {
  const osMap = {
    linux: 'linux',
    darwin: 'darwin',
    win32: 'windows',
  };
  const archMap = {
    x64: 'amd64',
    arm64: 'arm64',
  };
  const goos = osMap[platform];
  const goarch = archMap[arch];
  if (!goos || !goarch) {
    throw new Error(`Unsupported platform/arch for lyonbruv: ${platform}/${arch}`);
  }
  const ext = goos === 'windows' ? '.exe' : '';
  const assetName = `lyonbruv-${goos}-${goarch}${ext}`;
  return { goos, goarch, ext, assetName };
}

function getCacheBinaryPath(version, platform = process.platform, arch = process.arch) {
  const { ext } = resolveTarget(platform, arch);
  const baseDir =
    process.env.LYONBRUV_CACHE_DIR ||
    path.join(os.homedir(), '.cache', 'lyonbruv-npm', `v${version}`);
  return path.join(baseDir, `lyonbruv${ext}`);
}

function getDownloadBaseUrl(version) {
  if (process.env.LYONBRUV_DOWNLOAD_BASE) {
    return process.env.LYONBRUV_DOWNLOAD_BASE.replace(/\/+$/, '');
  }
  return `https://github.com/${REPO}/releases/download/v${version}`;
}

function fetchBuffer(url, redirects = 5) {
  return new Promise((resolve, reject) => {
    const client = url.startsWith('https:') ? https : http;
    const req = client.get(
      url,
      { headers: { 'User-Agent': 'lyonbruv-npm-installer' } },
      (res) => {
        if (
          res.statusCode &&
          res.statusCode >= 300 &&
          res.statusCode < 400 &&
          res.headers.location
        ) {
          res.resume();
          if (redirects <= 0) {
            reject(new Error(`Too many redirects fetching ${url}`));
            return;
          }
          const next = new URL(res.headers.location, url).toString();
          fetchBuffer(next, redirects - 1).then(resolve, reject);
          return;
        }
        if (res.statusCode !== 200) {
          res.resume();
          reject(new Error(`HTTP ${res.statusCode} fetching ${url}`));
          return;
        }
        const chunks = [];
        res.on('data', (c) => chunks.push(c));
        res.on('end', () => resolve(Buffer.concat(chunks)));
        res.on('error', reject);
      },
    );
    req.on('error', reject);
    req.setTimeout(30_000, () => {
      req.destroy(new Error(`Timeout fetching ${url}`));
    });
  });
}

function parseChecksumForAsset(checksumText, assetName) {
  for (const line of checksumText.split(/\r?\n/)) {
    const m = line.trim().match(/^([a-fA-F0-9]{64})\s+\*?(.+)$/);
    if (m && path.basename(m[2].trim()) === assetName) {
      return m[1].toLowerCase();
    }
  }
  return null;
}

function verifySha256(buf, expectedHex, assetName) {
  const actual = crypto.createHash('sha256').update(buf).digest('hex');
  if (actual !== expectedHex.toLowerCase()) {
    throw new Error(
      `SHA-256 mismatch for ${assetName}: expected ${expectedHex}, got ${actual}`,
    );
  }
}

async function ensureBinary(version, opts = {}) {
  const platform = opts.platform || process.platform;
  const arch = opts.arch || process.arch;
  const destPath = opts.destPath || getCacheBinaryPath(version, platform, arch);

  if (fs.existsSync(destPath) && !opts.force) {
    return destPath;
  }

  const { assetName } = resolveTarget(platform, arch);
  const baseUrl = (opts.baseUrl || getDownloadBaseUrl(version)).replace(/\/+$/, '');
  const binUrl = `${baseUrl}/${assetName}`;
  const sumsUrl = `${baseUrl}/SHA256SUMS`;

  const [binBuf, sumsBuf] = await Promise.all([
    fetchBuffer(binUrl),
    fetchBuffer(sumsUrl),
  ]);

  const expected = parseChecksumForAsset(sumsBuf.toString('utf8'), assetName);
  if (!expected) {
    throw new Error(`Asset ${assetName} not found in ${sumsUrl}`);
  }
  verifySha256(binBuf, expected, assetName);

  fs.mkdirSync(path.dirname(destPath), { recursive: true });
  const tmpPath = `${destPath}.tmp-${process.pid}-${Date.now()}`;
  fs.writeFileSync(tmpPath, binBuf, { mode: 0o755 });
  fs.renameSync(tmpPath, destPath);
  if (platform !== 'win32') {
    fs.chmodSync(destPath, 0o755);
  }
  return destPath;
}

module.exports = {
  resolveTarget,
  getCacheBinaryPath,
  getDownloadBaseUrl,
  parseChecksumForAsset,
  verifySha256,
  ensureBinary,
};
