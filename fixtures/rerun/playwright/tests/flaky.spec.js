const fs = require('fs');
const path = require('path');
const { test } = require('@playwright/test');

function once(name) {
  const p = path.join(process.env.FT_ONCE, name);
  if (!fs.existsSync(p)) {
    fs.writeFileSync(p, '');
    throw new Error('first attempt fails');
  }
}

test.describe('math (basic)', () => {
  test('passes', () => {});
  test('adds 1+1 = $2 "q" \'s\' café', ({}, info) => once('adds-' + info.project.name));
  test('has a tag @slow', ({}, info) => {
    if (info.project.name === 'firefox') once('tag');
  });
});
