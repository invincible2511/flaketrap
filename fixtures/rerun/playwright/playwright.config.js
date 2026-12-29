const { defineConfig } = require('@playwright/test');

// The project names are labels only; no test uses a browser.
module.exports = defineConfig({
  testDir: './tests',
  workers: 1,
  reporter: [['list'], ['junit', { outputFile: 'reports/report.xml' }]],
  projects: [{ name: 'chromium' }, { name: 'firefox' }],
});
