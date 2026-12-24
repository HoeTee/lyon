#!/usr/bin/env node
'use strict';

const { spawnSync } = require('node:child_process');
const pkg = require('../package.json');
const { ensureBinary } = require('../lib/download');

async function main() {
  let binPath;
  try {
    binPath = await ensureBinary(pkg.version);
  } catch (err) {
    console.error(`[lyonbruv] Failed to download native binary for v${pkg.version}: ${err.message}`);
    console.error(
      `[lyonbruv] Tip: set LYONBRUV_DOWNLOAD_BASE or download directly from https://github.com/HoeTee/lyon/releases`,
    );
    process.exit(1);
  }

  const res = spawnSync(binPath, process.argv.slice(2), { stdio: 'inherit' });
  if (res.error) {
    console.error(`[lyonbruv] Failed to launch ${binPath}: ${res.error.message}`);
    process.exit(1);
  }
  process.exit(res.status === null ? 1 : res.status);
}

main();
