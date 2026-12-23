const { spawn } = require('node:child_process');
const { mkdtemp, rm, writeFile } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { createInterface } = require('node:readline');
const { test: base, expect } = require('@playwright/test');

const binary = path.resolve(__dirname, '..', 'bin', process.platform === 'win32' ? 'careme.exe' : 'careme');
const test = base.extend({
  pauseReviews: [false, { option: true }],
  mockClerk: [false, { option: true }],
  careme: async ({ pauseReviews, mockClerk }, use, testInfo) => {
    const cwd = await mkdtemp(path.join(tmpdir(), 'careme-'));
    // Keep both the file caches and any real provider credentials out of the test.
    const server = spawn(binary, ['-addr', '127.0.0.1:0'], {
      cwd,
      env: {
        ENABLE_MOCKS: '1',
        INGREDIENT_GRADING_ENABLE: 'false',
        MOCK_WAIT_FOR_REVIEW: pauseReviews ? '1' : '0',
        CLERK_PUBLISHABLE_KEY: mockClerk ? 'pk_test_shopping' : '',
      },
    });
    const lines = createInterface({ input: server.stdout, signal: AbortSignal.timeout(10000) });
    let log = '';
    server.stdout.on('data', chunk => { log += chunk; });
    server.stderr.on('data', chunk => { log += chunk; });
    server.on('error', error => { log += error.message; });
    const closed = new Promise(resolve => server.once('close', (code, signal) => resolve({ code, signal })));
    try {
      let url;
      for await (const line of lines) {
        const match = line.match(/msg="Serving Careme" address=(127\.0\.0\.1:\d+)/);
        if (match) {
          url = 'http://' + match[1] + '/';
          break;
        }
      }
      server.stdout.resume();
      if (!url) throw new Error('Careme failed to start\n' + log);
      await use({ url, releaseReviews: () => server.stdin.end() });
    } finally {
      server.stdin.end();
      const stopped = server.kill('SIGTERM');
      const { code, signal } = await closed;
      await rm(cwd, { recursive: true, force: true });
      // Windows terminates the child directly instead of delivering SIGTERM to Go.
      const failed = code !== 0 && !(process.platform === 'win32' && stopped && signal === 'SIGTERM');
      if (failed || testInfo.status !== testInfo.expectedStatus) {
        await writeFile(testInfo.outputPath('careme.log'), log);
      }
      if (failed) throw new Error(`Careme exited with ${signal ?? code}\n${log}`);
    }
  },
  startURL: async ({ careme }, use) => use(careme.url),
  releaseReviews: async ({ careme }, use) => use(careme.releaseReviews),
});

module.exports = { test, expect };
