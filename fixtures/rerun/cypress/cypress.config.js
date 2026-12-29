const { defineConfig } = require('cypress');
const fs = require('fs');
const path = require('path');

module.exports = defineConfig({
  reporter: 'mocha-junit-reporter',
  reporterOptions: { mochaFile: 'results/[hash].xml' },
  video: false,
  screenshotOnRunFailure: false,
  e2e: {
    supportFile: false,
    setupNodeEvents(on) {
      on('task', {
        firstAttempt() {
          const p = path.join(process.env.FT_ONCE, 'cypress');
          if (fs.existsSync(p)) {
            return false;
          }
          fs.writeFileSync(p, '');
          return true;
        },
      });
    },
  },
});
