package cloudflare

// Scanning the JavaScript of a challenge page.
//
// A challenge page assigns its options as an object literal inside a script,
// with more code after it. The JSON5 reader takes a complete text only, so the
// end of the object is found here first, the same way the reference flow's
// prefix parse stops there.

import (
	"regexp"
	"strings"
)

// spaceChars is what the reference flow's patterns mean by `\s`: Unicode's
// White_Space characters. RE2's own `\s` covers ASCII only.
const spaceChars = `\t\n\v\f\r \x{85}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}`

// jsString matches a single- or double-quoted JavaScript string literal,
// escapes and line continuations included: the reference flow's `_JS_STRING`.
const jsString = `'(?:\\(?:\r\n|(?s:.))|[^'\\\r\n])*'|"(?:\\(?:\r\n|(?s:.))|[^"\\\r\n])*"`

// expressionSuffix matches what follows a value that is only part of a larger
// expression: comments and whitespace, then an operator, a member access, a
// call, or `in` / `instanceof`. The reference flow's `_EXPRESSION_SUFFIX`,
// anchored.
var expressionSuffix = pattern(
	`^(?:\s|//[^\r\n]*|/\*(?s:.)*?\*/)*(?:[.(\[?:,+*/%<>=!&|^\x60-]|\b(?:in|instanceof)\b)`)

// pattern compiles one of the page patterns, reading `\s` as [spaceChars].
//
// The patterns are literals, and the tests compile every one.
func pattern(source string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(source, `\s`, "["+spaceChars+"]"))
}

// objectEnd returns the index just past the `}` that closes the object literal
// source starts with.
//
// Braces inside string literals and comments do not count. It reports false
// when source does not start with `{` or the object never closes.
func objectEnd(source string) (int, bool) {
	if !strings.HasPrefix(source, "{") {
		return 0, false
	}
	depth := 0
	for index := 0; index < len(source); index++ {
		switch source[index] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return index + 1, true
			}
		case '\'', '"':
			closing, ok := closingQuote(source, index)
			if !ok {
				return 0, false
			}
			index = closing
		case '/':
			switch {
			case strings.HasPrefix(source[index:], "//"):
				// A line comment runs to the end of its line.
				end := strings.IndexByte(source[index+2:], '\n')
				if end < 0 {
					return 0, false
				}
				index += 2 + end
			case strings.HasPrefix(source[index:], "/*"):
				// A block comment runs to its `*/`; land on the closing `/`.
				end := strings.Index(source[index+2:], "*/")
				if end < 0 {
					return 0, false
				}
				index += 2 + end + 1
			}
		}
	}
	return 0, false
}

// closingQuote returns the index of the quote that closes the string literal
// opened at start.
//
// A backslash escapes whatever follows it, and a CRLF as a whole: that is a
// line continuation, which the decoder drops. A raw line break ends the search,
// since a JavaScript string cannot hold one.
func closingQuote(source string, start int) (int, bool) {
	quote := source[start]
	for index := start + 1; index < len(source); index++ {
		switch source[index] {
		case '\\':
			if strings.HasPrefix(source[index+1:], "\r\n") {
				index++
			}
			index++
		case '\n', '\r':
			return 0, false
		case quote:
			return index, true
		}
	}
	return 0, false
}

// continuesExpression reports whether the text after a value continues an
// expression, which makes the value something other than a plain assignment.
func continuesExpression(rest string) bool {
	return expressionSuffix.MatchString(rest)
}
