package auth

import (
	"errors"
	"strings"
	"unicode"
)

// ErrBadUsername explains the rule to whoever typed the name.
var ErrBadUsername = errors.New("a username is up to 64 letters, digits, spaces or . _ - @ +, and does not start with a dot")

// ValidUsername checks a name before a user row is created, wherever it
// comes from: the admin page, the CLI or a proxy's identity header. The name
// becomes a directory under imports/ (inbox, processed, failed), so it must
// be one plain path element; an e-mail address, which some SSO setups send,
// is fine. Existing users are not re-checked.
func ValidUsername(name string) error {
	if name == "" || len(name) > 64 || name != strings.TrimSpace(name) || name[0] == '.' {
		return ErrBadUsername
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" ._-@+", r) {
			return ErrBadUsername
		}
	}
	return nil
}
