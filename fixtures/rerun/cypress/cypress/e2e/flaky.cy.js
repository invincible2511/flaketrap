describe('math (basic)', () => {
  it('passes', () => {});

  it('fails once "q" \'s\'', () => {
    cy.task('firstAttempt').then((first) => {
      expect(first, 'first attempt').to.equal(false);
    });
  });
});
