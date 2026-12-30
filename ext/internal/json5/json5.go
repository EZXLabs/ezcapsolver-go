// Package json5 reads JSON5, the JavaScript literal syntax a Cloudflare
// challenge page writes its options in: unquoted keys, single-quoted strings,
// hexadecimal numbers, comments and trailing commas.
//
// The options travel on to the service as compact JSON, written exactly as the
// reference flow's json.dumps(separators=(",", ":"), allow_nan=False) writes
// them: keys in source order, every character outside printable ASCII escaped
// as \uXXXX, integers in decimal and other numbers in Python's shortest repr.
// No Go JSON5 library keeps the key order, so this package reads the text
// itself.
//
// A challenge page assigns its options as an object literal inside a script,
// with more code after it. The reference flow's
// json5.parse(script, consume_trailing=False) stops where the object ends;
// [ObjectEnd] finds that end first, so [Parse] only takes the object.
package json5

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// maxDepth bounds how deeply arrays and objects may nest, so a hostile page
// cannot exhaust the stack.
const maxDepth = 512

// kind is the type of a decoded value.
type kind int

const (
	kindNull kind = iota
	kindBool
	kindNumber
	kindString
	kindArray
	kindObject
)

// Value is one decoded value. Objects keep their members in source order.
type Value struct {
	kind kind
	// text is the value of a string, the JSON form of a number, or `true` /
	// `false`.
	text string
	// finite is false for a number JSON cannot hold: Infinity, NaN, or one
	// that overflows a float.
	finite  bool
	items   []Value
	members []member
}

// member is one property of an object.
type member struct {
	key   string
	value Value
}

// Text returns the value of a string, and false for a value of another kind.
func (v Value) Text() (string, bool) { return v.text, v.kind == kindString }

// Field returns the value of the object member named key, and false when there
// is none.
func (v Value) Field(key string) (Value, bool) {
	for _, member := range v.members {
		if member.key == key {
			return member.value, true
		}
	}
	return Value{}, false
}

// Compact writes the value as compact JSON, as Python's json.dumps with
// separators=(",", ":") and allow_nan=False does. It fails on a number JSON
// cannot hold.
func (v Value) Compact() (string, error) {
	var out strings.Builder
	if err := v.writeTo(&out); err != nil {
		return "", err
	}
	return out.String(), nil
}

// writeTo appends the compact JSON of the value to out.
func (v Value) writeTo(out *strings.Builder) error {
	switch v.kind {
	case kindNull:
		out.WriteString("null")
	case kindBool:
		out.WriteString(v.text)
	case kindNumber:
		if !v.finite {
			return fmt.Errorf("%s is out of range for JSON", v.text)
		}
		out.WriteString(v.text)
	case kindString:
		writeASCIIString(out, v.text)
	case kindArray:
		out.WriteByte('[')
		for index, item := range v.items {
			if index > 0 {
				out.WriteByte(',')
			}
			if err := item.writeTo(out); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case kindObject:
		out.WriteByte('{')
		for index, member := range v.members {
			if index > 0 {
				out.WriteByte(',')
			}
			writeASCIIString(out, member.key)
			out.WriteByte(':')
			if err := member.value.writeTo(out); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	}
	return nil
}

// writeASCIIString appends a JSON string literal with every character outside
// printable ASCII escaped, as Python's json.dumps does with ensure_ascii.
func writeASCIIString(out *strings.Builder, value string) {
	out.WriteByte('"')
	for _, character := range value {
		switch character {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		default:
			if character >= ' ' && character <= '~' {
				out.WriteRune(character)
				continue
			}
			// A character beyond the Basic Multilingual Plane goes out as its
			// UTF-16 surrogate pair.
			if high, low := utf16.EncodeRune(character); high != unicode.ReplacementChar {
				fmt.Fprintf(out, `\u%04x\u%04x`, high, low)
				continue
			}
			fmt.Fprintf(out, `\u%04x`, character)
		}
	}
	out.WriteByte('"')
}

// Parse reads source, which must hold exactly one JSON5 value, comments and
// whitespace aside.
func Parse(source string) (Value, error) {
	r := reader{source: source}
	r.skipSpace()
	value, err := r.value(0)
	if err != nil {
		return Value{}, err
	}
	if err := r.skipSpaceChecked(); err != nil {
		return Value{}, err
	}
	if r.position < len(source) {
		return Value{}, r.fail("unexpected text after the value")
	}
	return value, nil
}

// DecodeString decodes a quoted JavaScript string literal into its value.
func DecodeString(literal string) (string, error) {
	value, err := Parse(literal)
	if err == nil && value.kind != kindString {
		err = errors.New("not a string")
	}
	if err != nil {
		return "", fmt.Errorf("`%s` is not a JavaScript string literal: %w", literal, err)
	}
	return value.text, nil
}

// ObjectEnd returns the index just past the `}` that closes the object literal
// source starts with.
//
// Braces inside string literals and comments do not count. It reports false
// when source does not start with `{` or the object never closes.
func ObjectEnd(source string) (int, bool) {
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

// reader walks a JSON5 text.
type reader struct {
	source   string
	position int
	// broken is a comment that never closed, reported by the next check.
	broken error
}

// fail is an error at the current position.
func (r *reader) fail(problem string) error {
	return fmt.Errorf("%s at offset %d", problem, r.position)
}

// peek returns the character at the current position, and its width.
func (r *reader) peek() (rune, int) {
	if r.position >= len(r.source) {
		return utf8.RuneError, 0
	}
	return utf8.DecodeRuneInString(r.source[r.position:])
}

// skipSpace moves past whitespace and comments.
func (r *reader) skipSpace() {
	for r.position < len(r.source) {
		rest := r.source[r.position:]
		switch {
		case strings.HasPrefix(rest, "//"):
			end := strings.IndexFunc(rest, isLineTerminator)
			if end < 0 {
				end = len(rest)
			}
			r.position += end
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				r.broken = r.fail("unterminated comment")
				r.position = len(r.source)
				return
			}
			r.position += 2 + end + 2
		default:
			character, width := r.peek()
			if !isJSON5Space(character) {
				return
			}
			r.position += width
		}
	}
}

// skipSpaceChecked moves past whitespace and comments, reporting a comment
// that never closed.
func (r *reader) skipSpaceChecked() error {
	r.skipSpace()
	return r.broken
}

// value reads one value, depth levels inside arrays and objects.
func (r *reader) value(depth int) (Value, error) {
	if r.broken != nil {
		return Value{}, r.broken
	}
	if depth > maxDepth {
		return Value{}, r.fail("nested too deeply")
	}
	character, _ := r.peek()
	switch {
	case character == '{':
		return r.object(depth)
	case character == '[':
		return r.array(depth)
	case character == '"' || character == '\'':
		text, err := r.quoted()
		return Value{kind: kindString, text: text}, err
	case character == '+' || character == '-' || character == '.' || isDigit(character) ||
		character == 'I' || character == 'N':
		return r.number()
	}
	word := r.identifier()
	switch word {
	case "true", "false":
		return Value{kind: kindBool, text: word}, nil
	case "null":
		return Value{kind: kindNull}, nil
	case "":
		if r.position >= len(r.source) {
			return Value{}, r.fail("unexpected end of text")
		}
		return Value{}, r.fail(fmt.Sprintf("unexpected character %q", character))
	}
	return Value{}, r.fail(fmt.Sprintf("unexpected word %q", word))
}

// object reads an object. A repeated key keeps its first place and takes the
// last value, as a JavaScript object literal does.
func (r *reader) object(depth int) (Value, error) {
	r.position++ // {
	object := Value{kind: kindObject}
	if err := r.skipSpaceChecked(); err != nil {
		return Value{}, err
	}
	if r.consume('}') {
		return object, nil
	}
	for {
		key, err := r.key()
		if err != nil {
			return Value{}, err
		}
		if err := r.skipSpaceChecked(); err != nil {
			return Value{}, err
		}
		if !r.consume(':') {
			return Value{}, r.fail("expected `:` after a key")
		}
		r.skipSpace()
		item, err := r.value(depth + 1)
		if err != nil {
			return Value{}, err
		}
		object.set(key, item)
		if err := r.skipSpaceChecked(); err != nil {
			return Value{}, err
		}
		if r.consume('}') {
			return object, nil
		}
		if !r.consume(',') {
			return Value{}, r.fail("expected `,` or `}` in an object")
		}
		if err := r.skipSpaceChecked(); err != nil {
			return Value{}, err
		}
		if r.consume('}') {
			return object, nil
		}
	}
}

// set stores a member, in place when the key is already there.
func (v *Value) set(key string, item Value) {
	for index := range v.members {
		if v.members[index].key == key {
			v.members[index].value = item
			return
		}
	}
	v.members = append(v.members, member{key: key, value: item})
}

// array reads an array.
func (r *reader) array(depth int) (Value, error) {
	r.position++ // [
	array := Value{kind: kindArray}
	if err := r.skipSpaceChecked(); err != nil {
		return Value{}, err
	}
	if r.consume(']') {
		return array, nil
	}
	for {
		item, err := r.value(depth + 1)
		if err != nil {
			return Value{}, err
		}
		array.items = append(array.items, item)
		if err := r.skipSpaceChecked(); err != nil {
			return Value{}, err
		}
		if r.consume(']') {
			return array, nil
		}
		if !r.consume(',') {
			return Value{}, r.fail("expected `,` or `]` in an array")
		}
		if err := r.skipSpaceChecked(); err != nil {
			return Value{}, err
		}
		if r.consume(']') {
			return array, nil
		}
	}
}

// consume moves past expected when it comes next.
func (r *reader) consume(expected byte) bool {
	if r.position < len(r.source) && r.source[r.position] == expected {
		r.position++
		return true
	}
	return false
}

// key reads an object key: a string, or an identifier name.
func (r *reader) key() (string, error) {
	if character, _ := r.peek(); character == '"' || character == '\'' {
		return r.quoted()
	}
	start := r.position
	name, err := r.identifierName()
	if err != nil {
		return "", err
	}
	if name == "" {
		r.position = start
		return "", r.fail("expected a key")
	}
	return name, nil
}

// identifier reads a run of plain identifier characters, escapes not allowed:
// the words true, false and null.
func (r *reader) identifier() string {
	start := r.position
	for {
		character, width := r.peek()
		if width == 0 || !isIdentifierPart(character) {
			return r.source[start:r.position]
		}
		r.position += width
	}
}

// identifierName reads an ECMAScript identifier name, `\uXXXX` escapes
// included, or nothing when none starts here.
func (r *reader) identifierName() (string, error) {
	var name strings.Builder
	for {
		character, width := r.peek()
		if character == '\\' {
			r.position++
			if !r.consume('u') {
				return "", r.fail("expected `u` in an identifier escape")
			}
			escaped, err := r.hex(4)
			if err != nil {
				return "", err
			}
			character, width = rune(escaped), 0
		} else if width == 0 {
			return name.String(), nil
		}
		valid := isIdentifierPart(character)
		if name.Len() == 0 {
			valid = isIdentifierStart(character)
		}
		if !valid {
			if width == 0 {
				return "", r.fail("invalid character in an identifier escape")
			}
			return name.String(), nil
		}
		name.WriteRune(character)
		r.position += width
	}
}

// quoted reads a single- or double-quoted string.
func (r *reader) quoted() (string, error) {
	quote := r.source[r.position]
	r.position++
	var text strings.Builder
	for {
		if r.position >= len(r.source) {
			return "", r.fail("unterminated string")
		}
		switch character := r.source[r.position]; character {
		case quote:
			r.position++
			return text.String(), nil
		case '\\':
			r.position++
			if err := r.escape(&text); err != nil {
				return "", err
			}
		case '\n', '\r':
			return "", r.fail("line break in a string")
		default:
			character, width := r.peek()
			text.WriteRune(character)
			r.position += width
		}
	}
}

// escape reads the escape sequence after a backslash into text.
func (r *reader) escape(text *strings.Builder) error {
	character, width := r.peek()
	if width == 0 {
		return r.fail("unterminated string")
	}
	r.position += width
	switch character {
	case 'b':
		text.WriteByte('\b')
	case 'f':
		text.WriteByte('\f')
	case 'n':
		text.WriteByte('\n')
	case 'r':
		text.WriteByte('\r')
	case 't':
		text.WriteByte('\t')
	case 'v':
		text.WriteByte('\v')
	case '0':
		if next, _ := r.peek(); isDigit(next) {
			return r.fail("octal escape in a string")
		}
		text.WriteByte(0)
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return r.fail("octal escape in a string")
	case 'x':
		value, err := r.hex(2)
		if err != nil {
			return err
		}
		text.WriteRune(rune(value))
	case 'u':
		return r.unicodeEscape(text)
	case '\r':
		// A line continuation: \r\n counts as one line break.
		r.consume('\n')
	case '\n', '\u2028', '\u2029':
		// A line continuation.
	default:
		text.WriteRune(character)
	}
	return nil
}

// unicodeEscape reads the four hex digits of a `\u` escape into text, joining a
// surrogate pair. A lone surrogate, which Go text cannot hold, becomes U+FFFD.
func (r *reader) unicodeEscape(text *strings.Builder) error {
	unit, err := r.hex(4)
	if err != nil {
		return err
	}
	character := rune(unit)
	if utf16.IsSurrogate(character) && strings.HasPrefix(r.source[r.position:], `\u`) {
		mark := r.position
		r.position += 2
		low, err := r.hex(4)
		if err == nil {
			if joined := utf16.DecodeRune(character, rune(low)); joined != unicode.ReplacementChar {
				text.WriteRune(joined)
				return nil
			}
		}
		// Not the second half of a pair: leave it for the next escape.
		r.position = mark
	}
	text.WriteRune(character) // WriteRune writes U+FFFD for a surrogate
	return nil
}

// hex reads digits hexadecimal digits.
func (r *reader) hex(digits int) (uint64, error) {
	if r.position+digits > len(r.source) {
		return 0, r.fail("short hexadecimal escape")
	}
	value, err := strconv.ParseUint(r.source[r.position:r.position+digits], 16, 32)
	if err != nil {
		return 0, r.fail("invalid hexadecimal escape")
	}
	r.position += digits
	return value, nil
}

// number reads a number: decimal, hexadecimal, Infinity or NaN, with an
// optional sign.
//
// An integer keeps its exact value, as Python's int does; anything else is a
// float, written as Python's repr writes it.
func (r *reader) number() (Value, error) {
	start := r.position
	negative := false
	if sign := r.source[r.position]; sign == '+' || sign == '-' {
		negative = sign == '-'
		r.position++
	}
	rest := r.source[r.position:]
	switch {
	case strings.HasPrefix(rest, "Infinity"), strings.HasPrefix(rest, "NaN"):
		word := r.identifier()
		if word != "Infinity" && word != "NaN" {
			return Value{}, r.fail(fmt.Sprintf("unexpected word %q", word))
		}
		return Value{kind: kindNumber, text: r.source[start:r.position]}, nil
	case strings.HasPrefix(rest, "0x"), strings.HasPrefix(rest, "0X"):
		r.position += 2
		digits := r.run(isHexDigit)
		if digits == "" {
			return Value{}, r.fail("hexadecimal number without digits")
		}
		value, _ := new(big.Int).SetString(digits, 16)
		if negative {
			value.Neg(value)
		}
		return r.finishNumber(value.String(), true)
	}

	integer := r.run(isDigit)
	if len(integer) > 1 && integer[0] == '0' {
		return Value{}, r.fail("number with a leading zero")
	}
	fraction, exponent := "", ""
	isFloat := false
	if r.consume('.') {
		isFloat = true
		fraction = r.run(isDigit)
	}
	if integer == "" && fraction == "" {
		return Value{}, r.fail("number without digits")
	}
	if r.position < len(r.source) && (r.source[r.position] == 'e' || r.source[r.position] == 'E') {
		isFloat = true
		r.position++
		mark := r.position
		if r.position < len(r.source) && (r.source[r.position] == '+' || r.source[r.position] == '-') {
			r.position++
		}
		if r.run(isDigit) == "" {
			return Value{}, r.fail("exponent without digits")
		}
		exponent = "e" + r.source[mark:r.position]
	}
	if !isFloat {
		value, _ := new(big.Int).SetString(integer, 10)
		if negative {
			value.Neg(value)
		}
		return r.finishNumber(value.String(), true)
	}
	literal := integer + "." + fraction + exponent
	if integer == "" {
		literal = "0" + literal
	}
	parsed, err := strconv.ParseFloat(literal, 64)
	if negative {
		parsed = -parsed
	}
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return Value{}, r.fail("invalid number")
	}
	if math.IsInf(parsed, 0) {
		return r.finishNumber(r.source[start:r.position], false)
	}
	return r.finishNumber(pythonFloat(parsed), true)
}

// finishNumber checks that the number ends here, and returns it.
func (r *reader) finishNumber(text string, finite bool) (Value, error) {
	if character, width := r.peek(); width > 0 && (isIdentifierPart(character) || character == '.') {
		return Value{}, r.fail(fmt.Sprintf("unexpected character %q after a number", character))
	}
	return Value{kind: kindNumber, text: text, finite: finite}, nil
}

// run reads the characters that satisfy accepts.
func (r *reader) run(accepts func(rune) bool) string {
	start := r.position
	for r.position < len(r.source) && accepts(rune(r.source[r.position])) {
		r.position++
	}
	return r.source[start:r.position]
}

// pythonFloat writes a float as Python's repr does: the shortest digits that
// read back the same, in exponent form when the exponent is below -4 or at
// least 16, and with `.0` when nothing would mark it as a float.
func pythonFloat(value float64) string {
	scientific := strconv.FormatFloat(value, 'e', -1, 64)
	_, exponentText, _ := strings.Cut(scientific, "e")
	exponent, _ := strconv.Atoi(exponentText)
	if exponent < -4 || exponent >= 16 {
		return scientific
	}
	fixed := strconv.FormatFloat(value, 'f', -1, 64)
	if !strings.Contains(fixed, ".") {
		fixed += ".0"
	}
	return fixed
}

// isJSON5Space reports whether a character is JSON5 whitespace.
func isJSON5Space(character rune) bool {
	switch character {
	case '\t', '\n', '\v', '\f', '\r', ' ', '\u00a0', '\u2028', '\u2029', '\ufeff':
		return true
	}
	return unicode.Is(unicode.Zs, character)
}

// isLineTerminator reports whether a character ends a line comment.
func isLineTerminator(character rune) bool {
	return character == '\n' || character == '\r' || character == '\u2028' || character == '\u2029'
}

// isIdentifierStart reports whether a character can start an identifier name.
func isIdentifierStart(character rune) bool {
	return character == '$' || character == '_' || unicode.IsLetter(character) ||
		unicode.Is(unicode.Nl, character)
}

// isIdentifierPart reports whether a character can continue an identifier name.
func isIdentifierPart(character rune) bool {
	return isIdentifierStart(character) || unicode.In(character, unicode.Mn, unicode.Mc, unicode.Digit, unicode.Pc) ||
		character == '\u200c' || character == '\u200d'
}

// isDigit reports whether a character is an ASCII digit.
func isDigit(character rune) bool { return character >= '0' && character <= '9' }

// isHexDigit reports whether a character is an ASCII hexadecimal digit.
func isHexDigit(character rune) bool {
	return isDigit(character) || (character >= 'a' && character <= 'f') || (character >= 'A' && character <= 'F')
}
