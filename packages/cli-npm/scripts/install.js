'use strict';

const pkg = require('../package.json');
const { ensureBinary } = require('../lib/download');

async function main() {
  if (process.env.LYONBRUV_SKIP_DOWNLOAD === '1') {
    return;
  }
  try {
    const binPath = await ensureBinary(pkg.version);
    console.log(`[lyonbruv] Installed native binary to ${binPath}`);
  } catch (err) {
    // Do not fail npm install if offline or before first GitHub Release tag;
    // bin/lyonbruv.js will retry download on first invocation.
    console.warn(`[lyonbruv] Deferred binary download (${err.message}); will retry on first run.`);
  }
}

main();
