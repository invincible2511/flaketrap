describe('math', () => {
  it('adds two numbers', () => {
    cy.wrap(1 + 2).should('equal', 3);
  });

  it('fails with an assertion message', () => {
    expect(2 + 2).to.equal(5);
  });

  it.skip('is skipped', () => {
    expect(true).to.equal(false);
  });

  it('fails once then passes', () => {
    cy.task('firstAttempt').then((first) => {
      expect(first, 'first attempt').to.equal(false);
    });
  });

  it('fails on every attempt', () => {
    cy.wrap(false).should('be.true');
  });

  for (const [a, b, expected] of [[1, 2, 3], [2, 3, 5]]) {
    it(`add(${a}, ${b}) = ${expected}`, () => {
      cy.wrap(a + b).should('equal', expected);
    });
  }

  describe('nested', () => {
    it('works two levels down', () => {
      cy.wrap('ok').should('have.length', 2);
    });
  });
});
