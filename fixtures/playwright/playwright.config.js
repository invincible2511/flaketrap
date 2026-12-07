// @ts-check
const { defineConfig } = require('@playwright/test');

// The project names are labels only; no test uses a browser.
module.exports = defineConfig({
  testDir: './tests',
  retries: 2,
  workers: 1,
  reporter: [
    ['list'],
    ['junit', { outputFile: 'reports/report.xml' }],
    ['junit', { outputFile: 'reports/report-include-retries.xml', includeRetries: true }],
  ],
  projects: [{ name: 'chromium' }, { name: 'firefox' }],
});
