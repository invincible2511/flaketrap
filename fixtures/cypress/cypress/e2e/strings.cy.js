describe('strings', () => {
  it('handles café naïve input', () => {
    cy.wrap('café naïve'.normalize('NFC')).should('contain', 'é');
  });

  it('trims whitespace', () => {
    cy.wrap('  padded  '.trim()).should('equal', 'padded');
  });
});
