const { execFileSync } = require('node:child_process');
const { mkdirSync } = require('node:fs');
const path = require('node:path');

module.exports = async function buildFixture() {
  const root = path.resolve(__dirname, '..');
  mkdirSync(path.join(root, 'bin'), { recursive: true });
  execFileSync('go', ['test', '-c', '-o', 'bin/careme-playwright-fixture.test', './cmd/careme'], {
    cwd: root, stdio: 'inherit',
  });
};
