'use strict';

const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const { describe, it } = require('node:test');

const {
  resolveTarget,
  parseChecksumForAsset,
  verifySha256,
  ensureBinary,
} = require('../lib/download');

describe('lyonbruv npm launcher', () => {
  it('maps supported platforms and rejects unsupported targets', () => {
    assert.equal(resolveTarget('linux', 'x64').assetName, 'lyonbruv-linux-amd64');
    assert.equal(resolveTarget('darwin', 'arm64').assetName, 'lyonbruv-darwin-arm64');
    assert.equal(resolveTarget('win32', 'x64').assetName, 'lyonbruv-windows-amd64.exe');
    assert.throws(() => resolveTarget('freebsd', 'x64'), /Unsupported platform/);
  });

  it('downloads, verifies SHA-256, executes cached binary, and rejects tampered checksums', async () => {
    const scriptBody = Buffer.from('#!/bin/sh\necho "lyonbruv-ok:$1"\n', 'utf8');
    const validSha = crypto.createHash('sha256').update(scriptBody).digest('hex');
    const target = resolveTarget(process.platform, process.arch);

    let corruptChecksum = false;
    const server = http.createServer((req, res) => {
      if (req.url === `/${target.assetName}`) {
        res.writeHead(200);
        res.end(scriptBody);
        return;
      }
      if (req.url === '/SHA256SUMS') {
        res.writeHead(200);
        const sha = corruptChecksum ? '0'.repeat(64) : validSha;
        res.end(`${sha}  ${target.assetName}\n`);
        return;
      }
      res.writeHead(404);
      res.end('not found');
    });

    await new Promise((r) => server.listen(0, '127.0.0.1', r));
    const addr = server.address();
    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'lyonbruv-npm-test-'));

    try {
      const baseUrl = `http://127.0.0.1:${addr.port}`;
      const destPath = path.join(tmpDir, 'lyonbruv');

      // 1. Tampered SHA-256 must fail closed
      corruptChecksum = true;
      await assert.rejects(
        () => ensureBinary('0.1.0', { baseUrl, destPath, force: true }),
        /SHA-256 mismatch/,
      );
      assert.equal(fs.existsSync(destPath), false);

      // 2. Valid SHA-256 downloads and executes cleanly
      corruptChecksum = false;
      const installed = await ensureBinary('0.1.0', { baseUrl, destPath, force: true });
      assert.equal(installed, destPath);
      if (process.platform !== 'win32') {
        const run = spawnSync(installed, ['hello'], { encoding: 'utf8' });
        assert.equal(run.status, 0);
        assert.equal(run.stdout.trim(), 'lyonbruv-ok:hello');
      }

      // 3. Helper unit assertions
      assert.equal(
        parseChecksumForAsset(`${validSha}  *${target.assetName}\n`, target.assetName),
        validSha,
      );
      verifySha256(scriptBody, validSha, target.assetName);
    } finally {
      server.close();
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  });
});
