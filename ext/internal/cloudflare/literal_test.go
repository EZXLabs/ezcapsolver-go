package cloudflare

import (
	"regexp"
	"testing"
)

func TestObjectEndSkipsBracesInsideStringsAndComments(t *testing.T) {
	source := "{a: '}', b: \"{\", /* } */ c: 1, // }\n d: 2} tail"
	end, ok := objectEnd(source)
	if want := "{a: '}', b: \"{\", /* } */ c: 1, // }\n d: 2}"; !ok || source[:end] != want {
		t.Errorf("got %q, %v; want %q", source[:end], ok, want)
	}
}

func TestObjectEndSkipsAnEscapedQuote(t *testing.T) {
	source := `{a: 'it\'s }'} tail`
	end, ok := objectEnd(source)
	if want := `{a: 'it\'s }'}`; !ok || source[:end] != want {
		t.Errorf("got %q, %v; want %q", source[:end], ok, want)
	}
}

// TestObjectEndSkipsALineContinuation checks every line break a backslash can
// continue a string over, CRLF included, while a raw one still ends it.
func TestObjectEndSkipsALineContinuation(t *testing.T) {
	for _, lineBreak := range []string{"\n", "\r", "\r\n"} {
		source := "{a: 'x\\" + lineBreak + "}'} tail"
		end, ok := objectEnd(source)
		if want := "{a: 'x\\" + lineBreak + "}'}"; !ok || source[:end] != want {
			t.Errorf("%q: got %q, %v; want %q", lineBreak, source[:end], ok, want)
		}
	}
	if end, ok := objectEnd("{a: 'x\r\n'}"); ok {
		t.Errorf("a raw CRLF closed the object at %d", end)
	}
}

func TestObjectEndRejectsWhatIsNotAClosedObject(t *testing.T) {
	for _, source := range []string{"{a: 'x'", "{a: 'x}", "not an object", "{a: 'x\n'}", "{// open"} {
		if end, ok := objectEnd(source); ok {
			t.Errorf("%q closed at %d", source, end)
		}
	}
}

func TestAnObjectFollowedByAnOperatorIsAnExpression(t *testing.T) {
	for _, rest := range []string{" .foo", "\n// c\n+ 1", " in x", "/* c */ ? a : b", " .x", "instanceof y"} {
		if !continuesExpression(rest) {
			t.Errorf("%q continues the expression", rest)
		}
	}
	for _, rest := range []string{";var a", "\n", "", " instant", " index"} {
		if continuesExpression(rest) {
			t.Errorf("%q does not continue the expression", rest)
		}
	}
}

func TestJSStringMatchesOneWholeLiteral(t *testing.T) {
	literal := regexp.MustCompile(`^(?:` + jsString + `)`)
	if got := literal.FindString(`'a\'b' + 'c'`); got != `'a\'b'` {
		t.Errorf("got %q", got)
	}
	if got := literal.FindString("\"a\\\r\nb\" tail"); got != "\"a\\\r\nb\"" {
		t.Errorf("a line continuation belongs to the literal, got %q", got)
	}
	if got := literal.FindString("'open\nline'"); got != "" {
		t.Errorf("a raw line break ends no literal, got %q", got)
	}
}
