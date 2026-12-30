package catalogue

import (
	"fmt"
	"strings"
)

// Language is a script language a stub can be written in.
type Language string

// The supported stub languages. The runner executes all three: TypeScript and JavaScript in Deno,
// and Python in Monty, where every call takes keyword arguments only, as the Python stubs show.
const (
	TypeScript Language = "typescript"
	JavaScript Language = "javascript"
	Python     Language = "python"
)

// ParseLanguage reads a language name, ignoring case and surrounding space.
func ParseLanguage(s string) (Language, error) {
	switch l := Language(strings.ToLower(strings.TrimSpace(s))); l {
	case TypeScript, JavaScript, Python:
		return l, nil
	}
	return "", fmt.Errorf("unknown language %q: use typescript, javascript or python", s)
}

// commentPrefix starts a line comment in the language.
func (l Language) commentPrefix() string {
	if l == Python {
		return "#"
	}
	return "//"
}
