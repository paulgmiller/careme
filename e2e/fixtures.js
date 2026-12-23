const { spawn } = require('node:child_process');
const { writeFile } = require('node:fs/promises');
const path = require('node:path');
const { createInterface } = require('node:readline');
const { test: base, expect } = require('@playwright/test');

const root = path.resolve(__dirname, '..');
const test = base.extend({
  scenario: ['journey', { option: true }],
  startURL: async ({ scenario }, use, testInfo) => {
    const server = spawn(path.join(root, 'bin', 'careme-playwright-fixture.test'), ['-test.run=^TestPlaywrightServer$'], {
      cwd: path.join(root, 'cmd', 'careme'),
      env: { ...process.env, CAREME_PLAYWRIGHT_SCENARIO: scenario },
    });
    const lines = createInterface({ input: server.stdout });
    let log = '';
    server.stdout.on('data', chunk => { log += chunk; });
    server.stderr.on('data', chunk => { log += chunk; });
    server.on('error', error => { log += error.message; });
    const closed = new Promise(resolve => server.once('close', (code, signal) => resolve({ code, signal })));
    try {
      let startURL;
      for await (const line of lines) {
        if (line.startsWith('PLAYWRIGHT_URL=')) {
          startURL = line.slice('PLAYWRIGHT_URL='.length);
          break;
        }
      }
      server.stdout.resume();
      if (!startURL) throw new Error('Go fixture exited before startup\n' + log);
      await use(startURL);
    } finally {
      server.stdin.end();
      const { code, signal } = await closed;
      if (code !== 0 || testInfo.status !== testInfo.expectedStatus) {
        await writeFile(testInfo.outputPath('go-fixture.log'), log);
      }
      if (code !== 0) throw new Error(`Go fixture exited with ${signal ?? code}\n${log}`);
    }
  },
});

module.exports = { test, expect };
