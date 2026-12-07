// @ts-check
const { test, expect } = require('@playwright/test');

test.describe('math', () => {
  test('adds two numbers', () => {
    expect(1 + 2).toBe(3);
  });

  test('fails with an assertion message', () => {
    expect(2 * 2, 'two times two').toBe(5);
  });

  test.skip('is skipped for now', () => {
    expect(true).toBe(false);
  });

  // Retries run in a fresh worker, so key off the retry index instead of in-memory state.
  test('passes on the second attempt', ({}, testInfo) => {
    expect(testInfo.retry).toBeGreaterThan(0);
  });

  test('fails on every attempt', () => {
    throw new Error('always broken');
  });

  for (const [a, b, expected] of [[1, 1, 2], [2, 3, 5], [10, -4, 6]]) {
    test(`add(${a}, ${b}) = ${expected}`, () => {
      expect(a + b).toBe(expected);
    });
  }

  test.describe('nested', () => {
    test.describe('deeper', () => {
      test('works two levels down', () => {
        expect('ok').toHaveLength(2);
      });
    });
  });

  test('handles café naïve input', () => {
    expect('café naïve'.normalize('NFC')).toContain('é');
  });
});
