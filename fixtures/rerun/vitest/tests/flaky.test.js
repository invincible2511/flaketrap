import fs from 'node:fs';
import path from 'node:path';
import { describe, test } from 'vitest';

function once(name) {
  const p = path.join(process.env.FT_ONCE, name);
  if (!fs.existsSync(p)) {
    fs.writeFileSync(p, '');
    throw new Error('first attempt fails');
  }
}

describe('math (basic)', () => {
  test('passes', () => {});
  test('adds 1+1 = $2 "q" \'s\' café', () => once('adds'));
  describe('deeper', () => {
    test('works?', () => once('deeper'));
  });
});
