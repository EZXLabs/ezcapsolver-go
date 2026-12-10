package cloudflare

import (
	"strings"
	"testing"
)

// compactOf reads a JSON5 text and writes it back as compact JSON.
func compactOf(t *testing.T, source string) string {
	t.Helper()
	value, err := parseJSON5(source)
	if err != nil {
		t.Fatalf("%q did not parse: %v", source, err)
	}
	compact, err := value.compact()
	if err != nil {
		t.Fatalf("%q did not re-encode: %v", source, err)
	}
	return compact
}

func TestJSON5ObjectsKeepTheirKeyOrder(t *testing.T) {
	cases := []struct{ name, source, want string }{
		{
			name:   "unquoted keys and single quotes",
			source: `{zeta: 'z', alpha: "a", $mid_1: 'm'}`,
			want:   `{"zeta":"z","alpha":"a","$mid_1":"m"}`,
		},
		{
			name:   "comments and trailing commas",
			source: "{a: 1, /* note */ b: [1, 2,], // line\n c: {d: null,},}",
			want:   `{"a":1,"b":[1,2],"c":{"d":null}}`,
		},
		{
			name:   "a repeated key keeps its place and takes the last value",
			source: `{a: 1, b: 2, a: 3}`,
			want:   `{"a":3,"b":2}`,
		},
		{
			name:   "quoted and escaped keys",
			source: `{'a b': true, "c": false, d: 1}`,
			want:   `{"a b":true,"c":false,"d":1}`,
		},
		{name: "empty containers", source: `{a: {}, b: []}`, want: `{"a":{},"b":[]}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := compactOf(t, testCase.source); got != testCase.want {
				t.Errorf("got %s, want %s", got, testCase.want)
			}
		})
	}
}

// TestJSON5NumbersMatchPython pins numbers to what the reference flow's
// json.dumps writes: an int in decimal, a float in Python's repr.
func TestJSON5NumbersMatchPython(t *testing.T) {
	for source, want := range map[string]string{
		"0":                               "0",
		"-0":                              "0",
		"+7":                              "7",
		"0x1F":                            "31",
		"-0xff":                           "-255",
		"123456789012345678901234567890":  "123456789012345678901234567890",
		"1.5":                             "1.5",
		".5":                              "0.5",
		"5.":                              "5.0",
		"1e3":                             "1000.0",
		"2.5E-3":                          "0.0025",
		"1e15":                            "1000000000000000.0",
		"1e16":                            "1e+16",
		"1e-5":                            "1e-05",
		"-0.0":                            "-0.0",
		"0.1":                             "0.1",
		"123.456e2":                       "12345.6",
		"1.7976931348623157e308":          "1.7976931348623157e+308",
		"[0, -1, 0.25, 0x10, 3e2, 2.0e0]": "[0,-1,0.25,16,300.0,2.0]",
		"{a: Infinity, b: 1}":             "",
		"{a: -Infinity}":                  "",
		"{a: NaN}":                        "",
		"{a: 1e999}":                      "",
		"{a: 0xAbC}":                      `{"a":2748}`,
	} {
		value, err := parseJSON5(source)
		if err != nil {
			t.Errorf("%s: did not parse: %v", source, err)
			continue
		}
		got, err := value.compact()
		if want == "" {
			// json.dumps(allow_nan=False) refuses these, so the flow does too.
			if err == nil {
				t.Errorf("%s: want a re-encoding failure, got %s", source, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%s: got %s, %v; want %s", source, got, err, want)
		}
	}
}

// TestJSON5StringsDecodeEveryEscape covers the escapes a JavaScript string can
// hold, and the ASCII-only way they are written back.
func TestJSON5StringsDecodeEveryEscape(t *testing.T) {
	for literal, want := range map[string]string{
		`'\/?a=1'`:              "/?a=1",
		`"x\"y"`:                `x"y`,
		`'it\'s'`:               "it's",
		`'tab\tnl\nvt\v'`:       "tab\tnl\nvt\v",
		`'\0'`:                  "\x00",
		`'\x41\u00e9'`:          "A\u00e9",
		`'\ud83d\ude00'`:        "\U0001F600",
		`'\ud83d'`:              "\uFFFD",
		`'\q\%'`:                "q%",
		"'a\\\nb'":              "ab",
		"'a\\\r\nb'":            "ab",
		"'a\\\u2028b'":          "ab",
		"'line\u2028sep'":       "line\u2028sep",
		"'b\u00fccher'":         "b\u00fccher",
		"/* lead */ 'x' // end": "x",
	} {
		got, err := DecodeString(literal)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", literal, got, err, want)
		}
	}

	// Raw non-ASCII text, control characters, DEL, a quote and a backslash, as
	// json.dumps writes them with ensure_ascii.
	value, err := parseJSON5("{s: 'b\u00fccher \U0001F600', c: '\\x01\\x7f\"\\\\'}")
	if err != nil {
		t.Fatal(err)
	}
	got, err := value.compact()
	want := `{"s":"b\u00fccher \ud83d\ude00","c":"\u0001\u007f\"\\"}`
	if err != nil || got != want {
		t.Errorf("got %s, %v; want %s", got, err, want)
	}
}

func TestJSON5RejectsWhatIsNotJSON5(t *testing.T) {
	for _, source := range []string{
		"",
		"{",
		"{a: 1",
		"{a 1}",
		"{a: 1 b: 2}",
		"[1, 2",
		"{a: 'x}",
		"'multi\nline'",
		"'\\1'",
		"'\\01'",
		"01",
		"1a",
		"1.2.3",
		"1e",
		"0x",
		"Infinityx",
		"undefined",
		"{a: 1} tail",
		"/* never closed",
		"{a: /* never closed",
		"{1a: 2}",
		strings.Repeat("[", maxDepth+2),
	} {
		if value, err := parseJSON5(source); err == nil {
			t.Errorf("%q parsed into %+v", source, value)
		}
	}
	if _, err := DecodeString("oops"); err == nil || !strings.Contains(err.Error(), "oops") {
		t.Errorf("a bare word must fail with the literal named, got %v", err)
	}
	if _, err := DecodeString("'a' + 'b'"); err == nil {
		t.Error("an expression is not a string literal")
	}
	if _, err := DecodeString("1"); err == nil {
		t.Error("a number is not a string literal")
	}
}
