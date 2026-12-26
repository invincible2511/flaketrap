const { defineConfig } = require('cypress');
const fs = require('fs');
const os = require('os');
const path = require('path');

const COUNTER = path.join(os.tmpdir(), 'flaketrap-cypress-flaky.count');

module.exports = defineConfig({
  reporter: 'mocha-junit-reporter',
  reporterOptions: {
    mochaFile: 'results/[hash].xml',
  },
  retries: { runMode: 2, openMode: 0 },
  video: false,
  screenshotOnRunFailure: false,
  e2e: {
    supportFile: false,
    setupNodeEvents(on) {
      // Specs run in the browser, so the counter file is reached through a Node task.
      on('task', {
        firstAttempt() {
          if (fs.existsSync(COUNTER)) {
            return false;
          }
          fs.writeFileSync(COUNTER, '');
          return true;
        },
      });
    },
  },
});
