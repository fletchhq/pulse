package pulse

import (
	"strings"
	"unicode"
)

const maxFingerprint = 1000

// Fingerprint normalizes a SQL statement so executions that differ only in
// their values group together: literals and placeholders become ?, runs of
// whitespace one space, and IN lists of placeholders "(?...)". It keeps
// identifiers and keywords as written.
func Fingerprint(sql string) string {
	var b strings.Builder
	b.Grow(min(len(sql), maxFingerprint))
	rs := []rune(sql)
	space, glue := false, false
	emit := func(s string) {
		if space && !glue && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space, glue = false, false
		b.WriteString(s)
	}
	for i := 0; i < len(rs) && b.Len() < maxFingerprint; i++ {
		c := rs[i]
		switch {
		case unicode.IsSpace(c):
			space = true
		case c == '-' && i+1 < len(rs) && rs[i+1] == '-':
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			space = true
		case c == '/' && i+1 < len(rs) && rs[i+1] == '*':
			i += 2
			for i+1 < len(rs) && (rs[i] != '*' || rs[i+1] != '/') {
				i++
			}
			i++
			space = true
		case c == '\'':
			i++
			for i < len(rs) {
				if rs[i] == '\'' {
					if i+1 < len(rs) && rs[i+1] == '\'' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			emit("?")
		case c == '?' || c == '$' && i+1 < len(rs) && isDigit(rs[i+1]):
			for i+1 < len(rs) && isDigit(rs[i+1]) {
				i++
			}
			emit("?")
		case (c == ':' || c == '@') && i+1 < len(rs) && isIdentStart(rs[i+1]) && (i == 0 || rs[i-1] != ':'):
			for i+1 < len(rs) && isIdent(rs[i+1]) {
				i++
			}
			emit("?")
		case isDigit(c) && (i == 0 || !isIdent(rs[i-1])):
			for i+1 < len(rs) && (isDigit(rs[i+1]) || rs[i+1] == '.' || rs[i+1] == 'e' || rs[i+1] == 'E') {
				i++
			}
			emit("?")
		case isIdent(c):
			j := i
			for j+1 < len(rs) && isIdent(rs[j+1]) {
				j++
			}
			emit(string(rs[i : j+1]))
			i = j
		default:
			if c == ',' || c == ')' {
				space = false
			}
			emit(string(c))
			space, glue = c == ',', c == '('
		}
	}
	return collapseLists(b.String())
}

// collapseLists turns "(?, ?, ?)" into "(?...)" so IN lists of every
// length share a fingerprint.
func collapseLists(s string) string {
	for {
		i := strings.Index(s, "(?, ?")
		if i < 0 {
			return s
		}
		j := i + 1
		for strings.HasPrefix(s[j:], "?, ") {
			j += 3
		}
		if !strings.HasPrefix(s[j:], "?)") {
			return s
		}
		s = s[:i] + "(?...)" + s[j+2:]
	}
}

func isDigit(r rune) bool      { return r >= '0' && r <= '9' }
func isIdentStart(r rune) bool { return r == '_' || unicode.IsLetter(r) }
func isIdent(r rune) bool      { return isIdentStart(r) || isDigit(r) || r == '.' || r == '"' || r == '`' }
