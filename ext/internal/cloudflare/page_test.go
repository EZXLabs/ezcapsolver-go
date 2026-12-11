package cloudflare

import (
	"encoding/base64"
	"strings"
	"testing"
)

// challengePage is a challenge page, cut down to what the flow reads.
const challengePage = `<html><head><title>Just a moment...</title></head><body><script>(function(){window._cf_chl_opt = {cvId: '3',cZone: 'example.com',cType: 'managed',cRay: 'ray123',cH: 'ch-value',cUPMDTk: "\/?__cf_chl_tk=tk123",cFPWv: 'b',cITimeS: '1733650000',cTplC: 0,fa: "\/?__cf_chl_f_tk=fa123",md: 'md-value',mdrd: 'mdrd-value'};var cpo = document.createElement('script');cpo.src = '/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1?ray=ray123';history.replaceState(null, null, "\/?__cf_chl_rt_tk=rt123" + window._cf_chl_opt.cOgUHash);document.getElementsByTagName('head')[0].appendChild(cpo);}());</script></body></html>`

// optionsJSON is the options object of challengePage as compact JSON, in
// source order.
const optionsJSON = `{"cvId":"3","cZone":"example.com","cType":"managed","cRay":"ray123","cH":"ch-value","cUPMDTk":"/?__cf_chl_tk=tk123","cFPWv":"b","cITimeS":"1733650000","cTplC":0,"fa":"/?__cf_chl_f_tk=fa123","md":"md-value","mdrd":"mdrd-value"}`

// payloadJSON decodes a main_body payload back into its JSON text.
func payloadJSON(t *testing.T, payload string) string {
	t.Helper()
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("the payload is not base64: %v", err)
	}
	return string(decoded)
}

func TestPagesAreClassifiedByTheirMarkers(t *testing.T) {
	for page, want := range map[string]PageKind{
		challengePage: Challenge,
		"<script>window.__CF$cv$params={r:'a'};</script>" +
			`<script src="/cdn-cgi/challenge-platform/scripts/precursor/main.js"></script>`: Precursor,
		"<script>window.__CF$cv$params={r:'a'};</script>": JSD,
		"<html>ok</html>": Plain,
		challengePage + "<script>window.__CF$cv$params={r:'a'};</script>": Challenge,
	} {
		if got := Classify(page); got != want {
			t.Errorf("%.60s...: got %d, want %d", page, got, want)
		}
	}
}

func TestAChallengePageParsesIntoMainBody(t *testing.T) {
	mainBody, err := ParseChallengePage(challengePage, "https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	if mainBody.URL != "/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1?ray=ray123" {
		t.Errorf("url: got %q", mainBody.URL)
	}
	if mainBody.CH != "ch-value" || mainBody.CUPMDTk != "/?__cf_chl_tk=tk123" {
		t.Errorf("options: got %+v", mainBody)
	}
	if mainBody.ConcatHistoryReplaceState != "https://example.com/?__cf_chl_rt_tk=rt123" {
		t.Errorf("history: got %q", mainBody.ConcatHistoryReplaceState)
	}
	if got := payloadJSON(t, mainBody.Payload); got != optionsJSON {
		t.Errorf("payload\n got: %s\nwant: %s", got, optionsJSON)
	}
}

// TestAnOptionContinuedOverALineBreakParses checks that a line continuation in
// an option, CRLF included, is dropped from its value as the reference flow's
// json5 drops it.
func TestAnOptionContinuedOverALineBreakParses(t *testing.T) {
	for _, lineBreak := range []string{"\n", "\r", "\r\n"} {
		page := strings.Replace(challengePage, "md: 'md-value'", "md: 'md-\\"+lineBreak+"value'", 1)
		mainBody, err := ParseChallengePage(page, "https://example.com")
		if err != nil {
			t.Errorf("%q: %v", lineBreak, err)
			continue
		}
		if got := payloadJSON(t, mainBody.Payload); got != optionsJSON {
			t.Errorf("%q: payload\n got: %s\nwant: %s", lineBreak, got, optionsJSON)
		}
	}
}

func TestThePayloadEscapesNonASCIILikePython(t *testing.T) {
	page := strings.Replace(challengePage, "cZone: 'example.com'", "cZone: 'b\u00fccher.example'", 1)
	mainBody, err := ParseChallengePage(page, "https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	got := payloadJSON(t, mainBody.Payload)
	if !strings.Contains(got, `"cZone":"b\u00fccher.example"`) || strings.Contains(got, "\u00fc") {
		t.Errorf("got %s", got)
	}
}

func TestABrokenChallengePageIsRejected(t *testing.T) {
	cases := []struct {
		name, old, new, want string
	}{
		{"a missing option", "cH: 'ch-value',", "", "cH"},
		{"an empty option", "md: 'md-value'", "md: ''", "md"},
		{"an option that is not a string", "cvId: '3'", "cvId: 3", "cvId"},
		{"an object inside an expression", "mdrd: 'mdrd-value'};", "mdrd: 'mdrd-value'}.x;", "expression"},
		{"an object that is not static", "cTplC: 0", "cTplC: Math.floor(1)", "not a static object"},
		{"a history path without a token", `"\/?__cf_chl_rt_tk=rt123"`, `"\/?__cf_chl_rt_tk="`, "token"},
		{"no history path", "history.replaceState", "history.pushState", "history path not found"},
		{"no script address", "cpo.src = ", "cpo.href = ", "challenge script address not found"},
		{"no options", "window._cf_chl_opt = ", "window._cf_other = ", "not found"},
		{"no challenge at all", "cf_chl_rt_tk", "rt_tk", "no 5-second challenge"},
	}
	t.Run("an object that never closes", func(t *testing.T) {
		// Both the object's brace and the function's after it go, so nothing
		// in the script closes the object.
		page := strings.NewReplacer("mdrd: 'mdrd-value'}", "mdrd: 'mdrd-value'", "}());", ");").
			Replace(challengePage)
		_, err := ParseChallengePage(page, "https://example.com")
		if err == nil || !strings.Contains(err.Error(), "closed object") {
			t.Errorf("want an error naming the closed object, got %v", err)
		}
	})
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			page := strings.Replace(challengePage, testCase.old, testCase.new, 1)
			if page == challengePage {
				t.Fatalf("the replacement of %q changed nothing", testCase.old)
			}
			_, err := ParseChallengePage(page, "https://example.com")
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Errorf("want an error naming %q, got %v", testCase.want, err)
			}
		})
	}
}

func TestALiteralPointingOffTheSiteIsRejected(t *testing.T) {
	const script = "/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1?ray=ray123"
	const history = `\/?__cf_chl_rt_tk`
	cases := []struct {
		old, new, what string
	}{
		// Appended to the origin, these make it userinfo, extend its host or
		// change its port.
		{script, "@127.0.0.1:2379/version", "challenge script address"},
		{script, ".attacker.example/x.js", "challenge script address"},
		{script, "attacker.example/x.js", "challenge script address"},
		{script, ":8443/x.js", "challenge script address"},
		// These name another host to a URL resolver.
		{script, "//attacker.example/x.js", "challenge script address"},
		{script, `/\\attacker.example/x.js`, "challenge script address"},
		{script, "https://attacker.example/x.js", "challenge script address"},
		{history, `@attacker.example\/?__cf_chl_rt_tk`, "history path"},
		{history, `\/\/attacker.example\/?__cf_chl_rt_tk`, "history path"},
	}
	for _, testCase := range cases {
		t.Run(testCase.new, func(t *testing.T) {
			page := strings.Replace(challengePage, testCase.old, testCase.new, 1)
			if page == challengePage {
				t.Fatalf("the replacement of %q changed nothing", testCase.old)
			}
			_, err := ParseChallengePage(page, "https://example.com")
			if want := testCase.what + " is not a path on the site"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("want an error saying %q, got %v", want, err)
			}
		})
	}
}

func TestJSDParamsAreReadLikeTheReference(t *testing.T) {
	page := func(object string) string {
		return "<script>window.__CF$cv$params=" + object + ";</script>"
	}
	params, err := ParseJSDParams(page("{r:'ray1',t:'MTcz'}"))
	if err != nil || params != (JSDParams{R: "ray1", T: "MTcz"}) {
		t.Errorf("got %+v, %v", params, err)
	}
	if params, err := ParseJSDParams(page("{r:'ray1',t:'x',api:true}")); err != nil || !params.API {
		t.Errorf("api: got %+v, %v", params, err)
	}
	if params, err := ParseJSDParams(page("{r:'ray1'}")); err != nil || params.T != "" {
		t.Errorf("no t: got %+v, %v", params, err)
	}
	for _, broken := range []string{"{t:'x'}", "{r:''}", "{r:'ray1',t:x}", "{r:'ray1"} {
		if params, err := ParseJSDParams(page(broken)); err == nil {
			t.Errorf("%s: got %+v", broken, params)
		}
	}
	if _, err := ParseJSDParams("<html>no params</html>"); err == nil {
		t.Error("a page without the assignment must fail")
	}
}

func TestTheChallengeTokenComesFromCUPMDTk(t *testing.T) {
	for source, want := range map[string]string{
		"/?__cf_chl_tk=tk123":          "__cf_chl_tk=tk123",
		"/?a=1&__cf_chl_tk=tk123&b=2":  "__cf_chl_tk=tk123",
		"/?__cf_chl_tk=tk123 trailing": "__cf_chl_tk=tk123",
	} {
		if got, err := ChallengeToken(source); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", source, got, err, want)
		}
	}
	for _, broken := range []string{"/?__cf_chl_tk=", "/?x=1"} {
		if got, err := ChallengeToken(broken); err == nil {
			t.Errorf("%s: got %q", broken, got)
		}
	}
}
