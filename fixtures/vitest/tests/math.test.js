import { describe, expect, test } from 'vitest';

let flakyAttempts = 0;

describe('math', () => {
  test('adds two numbers', () => {
    expect(1 + 2).toBe(3);
  });

  test('fails with an assertion message', () => {
    expect(2 * 2).toBe(5);
  });

  test.skip('is skipped for now', () => {
    expect(true).toBe(false);
  });

  test('passes on the second attempt', () => {
    flakyAttempts += 1;
    expect(flakyAttempts).toBeGreaterThan(1);
  });

  test('fails on every attempt', () => {
    throw new Error('always broken');
  });

  test.each([
    [1, 1, 2],
    [2, 3, 5],
    [10, -4, 6],
  ])('add(%i, %i) = %i', (a, b, expected) => {
    expect(a + b).toBe(expected);
  });

  describe('nested', () => {
    describe('deeper', () => {
      test('works two levels down', () => {
        expect('ok').toHaveLength(2);
      });
    });
  });

  test('handles café naïve input', () => {
    expect('café naïve'.normalize('NFC')).toContain('é');
  });
});
