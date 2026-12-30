package catalogue

// Suggest returns up to three function names close to name, nearest first, for a name that a
// script used and the catalogue does not hold. It is the same matching describe uses for an
// unknown name, and it draws only on this catalogue: give it the visible one, and a name the
// policy hides is never suggested.
func (c *Catalogue) Suggest(name string) []string {
	return c.suggest(truncateRunes(flatten(cleanText(name), maxRequestedNameRunes), maxRequestedNameRunes))
}
