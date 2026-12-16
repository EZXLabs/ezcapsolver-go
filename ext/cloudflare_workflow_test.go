package ext_test

// The Cloudflare workflows end to end, against one local server standing in for
// the protected site, Cloudflare and the EzCaptchaSolver API. The browser side
// runs on the real lkrequest library, through a session built the way a caller
// builds one.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EZXLabs/ezcapsolver-go"
	"github.com/EZXLabs/ezcapsolver-go/ext"
	"github.com/EZXLabs/lkrequest-go/lkrequest"
)

const (
	cfPNG                 = "\x89PNG\r\n\x1a\nimage"
	cfTurnstilePage       = "<html>turnstile</html>"
	cfChallengeScriptPath = "/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"
	cfJSDSubmitPath       = "/cdn-cgi/challenge-platform/h/b/jsd/r/ray9"
	cfJSDScriptPath       = "/cdn-cgi/challenge-platform/h/b/scripts/jsd/abc/main.js"
	// cfWidgetPage is the page a standalone widget sits on.
	cfWidgetPage = "https://example.com/login"
	// cfChallengePage is a challenge page, cut down to what the flow reads.
	cfChallengePage = `<html><head><title>Just a moment...</title></head><body><script>(function(){window._cf_chl_opt = {cvId: '3',cZone: 'example.com',cType: 'managed',cRay: 'ray123',cH: 'ch-value',cUPMDTk: "\/?__cf_chl_tk=tk123",cFPWv: 'b',cITimeS: '1733650000',cTplC: 0,fa: "\/?__cf_chl_f_tk=fa123",md: 'md-value',mdrd: 'mdrd-value'};var cpo = document.createElement('script');cpo.src = '/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1?ray=ray123';history.replaceState(null, null, "\/?__cf_chl_rt_tk=rt123" + window._cf_chl_opt.cOgUHash);document.getElementsByTagName('head')[0].appendChild(cpo);}());</script></body></html>`
	// cfOptionsJSON is the options object of cfChallengePage as compact JSON,
	// in source order.
	cfOptionsJSON = `{"cvId":"3","cZone":"example.com","cType":"managed","cRay":"ray123","cH":"ch-value","cUPMDTk":"/?__cf_chl_tk=tk123","cFPWv":"b","cITimeS":"1733650000","cTplC":0,"fa":"/?__cf_chl_f_tk=fa123","md":"md-value","mdrd":"mdrd-value"}`
	// cfJSDPage is a JSD challenge page, cut down to what the flow reads.
	cfJSDPage = "<html><script>window.__CF$cv$params={r:'ray9',t:'MTcz'};</script></html>"
)

// cfUserAgent is the User-Agent of Chrome major.
func cfUserAgent(major int) string {
	return fmt.Sprintf("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "+
		"(KHTML, like Gecko) Chrome/%d.0.0.0 Safari/537.36", major)
}

// cfIdentity is step 1's answer: a Chrome major browser.
func cfIdentity(major int) map[string]any {
	return map[string]any{
		"user_agent":                  cfUserAgent(major),
		"sec_ch_ua":                   fmt.Sprintf(`"Chromium";v="%d"`, major),
		"sec_ch_ua_full_version":      fmt.Sprintf(`"%d.0.0.0"`, major),
		"sec_ch_ua_full_version_list": fmt.Sprintf(`"Chromium";v="%d.0.0.0"`, major),
		"accept_language":             "en-US,en;q=0.9",
		"sec_ch_ua_platform_version":  `"15.0.0"`,
	}
}

// cfEncode is text as base64.
func cfEncode(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }

// cfNormalize turns a Go value into what decoding its JSON gives, so expected
// fields compare equal to decoded ones.
func cfNormalize(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

// cfAnswer answers the API's step requests that match it, a set number of
// times, like a mock: answers are tried in the order they were added, each
// until it has its hits.
type cfAnswer struct {
	name  string
	match func(task map[string]any) bool
	reply string
	want  int
	got   int
}

// cfServer is the local server, and what it was sent.
type cfServer struct {
	t      *testing.T
	server *httptest.Server
	url    string

	mu      sync.Mutex
	answers []*cfAnswer
	hits    map[string]int
	// lastAt is when each route, each post body and each step was last
	// requested.
	lastAt map[string]time.Time

	// How the site and Cloudflare answer.
	bigArrayReply string
	imageType     string
	verdictStatus int
	verdictBody   string
	jsdLocation   string // guarded by mu: tests change it while the server runs
}

// newCFServer starts the server with every route a run may touch.
func newCFServer(t *testing.T) *cfServer {
	t.Helper()
	// A challenge page would pause before step 8; the tests of that pause set
	// their own.
	previousDelay := *ext.SmallFlowDelay
	*ext.SmallFlowDelay = 0
	t.Cleanup(func() { *ext.SmallFlowDelay = previousDelay })

	s := &cfServer{
		t: t, hits: map[string]int{}, lastAt: map[string]time.Time{},
		bigArrayReply: "big-array-reply", imageType: "image/png",
		verdictStatus: http.StatusOK, verdictBody: "<html>welcome</html>",
		jsdLocation: cfJSDScriptPath,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /createSyncTask", s.api)
	s.route(mux, "GET /{$}", func(w http.ResponseWriter, _ *http.Request, _ string) {
		// Cloudflare serves its challenge with an error status.
		w.Header().Set("Set-Cookie", "__cf_bm=bm1; Path=/")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, cfChallengePage)
	})
	s.route(mux, "GET "+cfChallengeScriptPath, func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = io.WriteString(w, "challenge-script")
	})
	s.route(mux, "POST /flow/1", func(w http.ResponseWriter, r *http.Request, body string) {
		switch body {
		case "enc-2":
			// The jar's cookie rides in the empty Cookie header the flow sends.
			if r.Header.Get("Cf-Chl") != "ch-value" || !strings.Contains(r.Header.Get("Cookie"), "__cf_bm=bm1") {
				s.t.Errorf("the first flow post was sent with %v", r.Header)
			}
			_, _ = io.WriteString(w, "first-flow-reply")
		case "enc-8":
			_, _ = io.WriteString(w, "small-array-reply")
		default:
			s.t.Errorf("unexpected post to /flow/1: %q", body)
		}
	})
	s.route(mux, "GET /turnstile", func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = io.WriteString(w, cfTurnstilePage)
	})
	s.route(mux, "GET /cdn-cgi/challenge-platform/h/{version}/turnstile/", func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = io.WriteString(w, cfTurnstilePage)
	})
	s.route(mux, "POST /flow/2", func(w http.ResponseWriter, _ *http.Request, body string) {
		switch body {
		case "enc-4":
			_, _ = io.WriteString(w, "turnstile-flow-reply")
		case "enc-6":
			_, _ = io.WriteString(w, s.bigArrayReply)
		case "enc-7":
			_, _ = io.WriteString(w, "click-reply")
		default:
			s.t.Errorf("unexpected post to /flow/2: %q", body)
		}
	})
	s.route(mux, "GET /probe/status", func(http.ResponseWriter, *http.Request, string) {})
	s.route(mux, "GET /probe/image.png", func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.Header().Set("Content-Type", s.imageType)
		_, _ = io.WriteString(w, cfPNG)
	})
	s.route(mux, "GET /probe/token", func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.Header().Set("Cf-Chl-Peek", " peek ")
	})
	s.route(mux, "POST /{$}", func(w http.ResponseWriter, r *http.Request, body string) {
		if want := s.url + "/?__cf_chl_tk=tk123"; body != "md=abc&r=1" || r.Header.Get("Referer") != want {
			s.t.Errorf("the final submission was %q with referer %q", body, r.Header.Get("Referer"))
		}
		w.Header().Set("Set-Cookie", "cf_clearance=clear1; Path=/")
		w.WriteHeader(s.verdictStatus)
		_, _ = io.WriteString(w, s.verdictBody)
	})
	s.route(mux, "GET /cdn-cgi/challenge-platform/scripts/jsd/main.js", func(w http.ResponseWriter, r *http.Request, _ string) {
		if r.URL.Query().Get("ray") != "ray9" {
			s.t.Errorf("the JSD script was asked for with %q", r.URL.RawQuery)
		}
		s.mu.Lock()
		location := s.jsdLocation
		s.mu.Unlock()
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	})
	// Nothing should ever reach this: it stands for a host the page must not
	// aim the session at.
	s.route(mux, "GET /internal", func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = io.WriteString(w, "internal")
	})
	s.route(mux, "GET "+cfJSDScriptPath, func(w http.ResponseWriter, _ *http.Request, _ string) {
		_, _ = io.WriteString(w, "jsd-script")
	})
	s.route(mux, "POST "+cfJSDSubmitPath, func(w http.ResponseWriter, _ *http.Request, body string) {
		if body != "jsd-payload" {
			s.t.Errorf("the JSD submission was %q", body)
		}
		w.Header().Set("Set-Cookie", "cf_clearance=clear-jsd; Path=/")
	})
	s.server = httptest.NewServer(mux)
	s.url = s.server.URL
	t.Cleanup(s.server.Close)
	t.Cleanup(s.checkAnswers)
	return s
}

// route serves pattern, counting its requests under the pattern and, for a
// post, under the pattern and its body.
func (s *cfServer) route(mux *http.ServeMux, pattern string, serve func(http.ResponseWriter, *http.Request, string)) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.hits[pattern]++
		s.lastAt[pattern] = time.Now()
		if r.Method == http.MethodPost {
			s.hits[pattern+" "+string(body)]++
			s.lastAt[pattern+" "+string(body)] = time.Now()
		}
		s.mu.Unlock()
		serve(w, r, string(body))
	})
}

// wantHits checks how often routes were requested.
func (s *cfServer) wantHits(want map[string]int) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for route, count := range want {
		if s.hits[route] != count {
			s.t.Errorf("%s: requested %d times, want %d", route, s.hits[route], count)
		}
	}
}

// api answers a step with the first answer that matches it and has hits left.
func (s *cfServer) api(w http.ResponseWriter, r *http.Request) {
	var envelope struct {
		Task map[string]any `json:"task"`
	}
	if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
		s.t.Errorf("the API was sent something that is not JSON: %v", err)
	}
	s.mu.Lock()
	s.lastAt[fmt.Sprintf("step %v", envelope.Task["step"])] = time.Now()
	var chosen *cfAnswer
	for _, answer := range s.answers {
		if answer.got < answer.want && answer.match(envelope.Task) {
			chosen = answer
			answer.got++
			break
		}
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if chosen == nil {
		s.t.Errorf("no answer prepared for task %v", envelope.Task)
		_, _ = io.WriteString(w, `{"errorId":1,"errorCode":"ERROR_NO_ANSWER","errorDescription":"none prepared"}`)
		return
	}
	_, _ = io.WriteString(w, chosen.reply)
}

// checkAnswers checks that every answer was used exactly as often as expected.
func (s *cfServer) checkAnswers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, answer := range s.answers {
		if answer.got != answer.want {
			s.t.Errorf("%s: asked %d times, want %d", answer.name, answer.got, answer.want)
		}
	}
}

// add registers an answer to the steps matching it.
func (s *cfServer) add(name string, match func(map[string]any) bool, reply string, want int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers = append(s.answers, &cfAnswer{name: name, match: match, reply: reply, want: want})
}

// stepMatcher matches a CloudFlareTaskProxyless step carrying at least fields.
func (s *cfServer) stepMatcher(step int, fields map[string]any) func(map[string]any) bool {
	want, _ := cfNormalize(s.t, fields).(map[string]any)
	return func(task map[string]any) bool {
		if task["type"] != "CloudFlareTaskProxyless" || task["step"] != float64(step) {
			return false
		}
		for key, value := range want {
			if !reflect.DeepEqual(task[key], value) {
				return false
			}
		}
		return true
	}
}

// answer answers a step carrying at least fields with solution, want times.
func (s *cfServer) answer(step int, fields map[string]any, solution any, want int) {
	encoded, err := json.Marshal(solution)
	if err != nil {
		s.t.Fatal(err)
	}
	s.add(fmt.Sprintf("step %d %v", step, fields), s.stepMatcher(step, fields),
		`{"errorId":0,"status":"ready","solution":`+string(encoded)+`}`, want)
}

// answerExact answers a step whose task is exactly task with solution, want
// times, so a field the step does not take fails the match.
func (s *cfServer) answerExact(task map[string]any, solution any, want int) {
	expected := cfNormalize(s.t, task)
	encoded, err := json.Marshal(solution)
	if err != nil {
		s.t.Fatal(err)
	}
	s.add(fmt.Sprintf("exact task %v", task), func(got map[string]any) bool {
		return reflect.DeepEqual(any(got), expected)
	}, `{"errorId":0,"status":"ready","solution":`+string(encoded)+`}`, want)
}

// refuse refuses the steps match accepts with an error code, want times.
func (s *cfServer) refuse(name string, match func(map[string]any) bool, code string, want int) {
	s.add(name, match,
		`{"errorId":1,"errorCode":"`+code+`","errorDescription":"not supported"}`, want)
}

// client is an API client pointed at the server, logging to logger when it is
// not nil.
func (s *cfServer) client(logger *slog.Logger) *ezcapsolver.EzCapSolverClient {
	s.t.Helper()
	options := []ezcapsolver.Option{
		ezcapsolver.WithClientKey("client-key"),
		ezcapsolver.WithBaseURLs(s.url, s.url),
	}
	if logger != nil {
		options = append(options, ezcapsolver.WithLogger(logger))
	}
	client, err := ezcapsolver.NewClient(options...)
	if err != nil {
		s.t.Fatalf("building the client failed: %v", err)
	}
	return client
}

// workflows are the Cloudflare workflows of a new client, with standalone
// Turnstile pages served by this server.
func (s *cfServer) workflows() *ext.Cloudflare {
	cf := ext.NewCloudflare(s.client(nil))
	ext.SetChallengesOrigin(cf, s.url)
	return cf
}

// cfSession is a session the way a caller builds one, with redirects off.
func cfSession(t *testing.T) *lkrequest.Session {
	t.Helper()
	client, err := lkrequest.NewClientBuilder().Build()
	if err != nil {
		t.Fatalf("building the lkrequest client: %v", err)
	}
	t.Cleanup(client.Close)
	session, err := lkrequest.NewSessionBuilder(client).DisableRedirects().Build()
	if err != nil {
		t.Fatalf("building the session: %v", err)
	}
	t.Cleanup(session.Close)
	return session
}

// refusedWith reports whether err is the service refusing a step with code.
func refusedWith(err error, code string) bool {
	var refusal *ezcapsolver.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == code
}

// -- Challenge pages ---------------------------------------------------------

// challengeSite prepares every API step of one challenge page run.
func (s *cfServer) challengeSite() {
	url := s.url
	clicks := 0
	smallFlow := s.bigArrayReply
	if len([]rune(s.bigArrayReply)) >= 12_000 {
		clicks, smallFlow = 1, "click-reply"
	}
	mainBody := map[string]any{
		"payload":                    cfEncode(cfOptionsJSON),
		"url":                        cfChallengeScriptPath + "?ray=ray123",
		"cH":                         "ch-value",
		"cUPMDTk":                    "/?__cf_chl_tk=tk123",
		"concat_historyReplaceState": url + "/?__cf_chl_rt_tk=rt123",
	}
	script := map[string]any{
		"payload":         map[string]any{"s": 4},
		"second_flow_url": url + "/flow/2",
		"TurnstilecH":     "ts-ch",
		"encodePayload":   "enc-4",
	}

	s.answer(1, nil, cfIdentity(157), 1)
	s.answer(2, map[string]any{
		"websiteURL":             url + "/",
		"sec_ch_ua_full_version": `"157.0.0.0"`,
		"first_script_text":      cfEncode("challenge-script"),
		"main_body":              mainBody,
	}, map[string]any{"payload": map[string]any{"s": 2}, "first_flow_url": url + "/flow/1", "encodePayload": "enc-2"}, 1)
	s.answer(3, map[string]any{
		"first_flow_5s":            "first-flow-reply",
		"websiteURL":               url + "/",
		"script_5s_payload":        map[string]any{"s": 2},
		"script_5s_first_flow_url": url + "/flow/1",
		"main_body":                mainBody,
	}, map[string]any{"payload": map[string]any{"s": 3}, "turnPageUrl": url + "/turnstile"}, 1)
	s.answer(4, map[string]any{
		"turnstile_page":                 cfEncode(cfTurnstilePage),
		"first_flow_data_5s_payload":     map[string]any{"s": 3},
		"first_flow_data_5s_turnPageUrl": url + "/turnstile",
		"main_body":                      mainBody,
	}, script, 1)
	s.answer(5, map[string]any{"turnstile_first_flow": "turnstile-flow-reply", "turnstile_script": script},
		map[string]any{
			"payload":    map[string]any{"s": 5},
			"token_url":  url + "/probe/token",
			"status_url": url + "/probe/status",
			"socket":     false,
			"png_url":    url + "/probe/image.png",
		}, 1)
	s.answer(6, map[string]any{"ok_token": "peek", "status": "status_200", "png_base64": cfEncode(cfPNG)},
		map[string]any{"payload": map[string]any{"s": 6}, "encodePayload": "enc-6"}, 1)
	s.answer(7, map[string]any{"big_array_response": s.bigArrayReply, "big_array_payload": map[string]any{"s": 6}},
		map[string]any{"encodePayload": "enc-7"}, clicks)
	s.answer(8, map[string]any{
		"small_flow":                 smallFlow,
		"is_click":                   clicks == 1,
		"first_flow_data_5s_payload": map[string]any{"s": 3},
		"script_5s_payload":          map[string]any{"s": 2},
		"turnstile_script_payload":   map[string]any{"s": 4},
		"big_array_payload":          map[string]any{"s": 6},
	}, map[string]any{"encodePayload": "enc-8"}, 1)
	s.answer(9, map[string]any{"small_array_response": "small-array-reply", "script_5s_payload": map[string]any{"s": 2}},
		map[string]any{"encodePayload": "md=abc&r=1"}, 1)
}

// clearChallengePage fetches the challenge page through a new session, the way
// a caller would, and runs the challenge workflow on it with that session.
func (s *cfServer) clearChallengePage(cf *ext.Cloudflare) (*ext.CloudflareClearance, error) {
	s.t.Helper()
	session := cfSession(s.t)
	page, err := session.Get(s.url + "/").SendWithContext(s.t.Context())
	if err != nil {
		s.t.Fatalf("fetching the page: %v", err)
	}
	html := page.String()
	page.Close()
	return cf.SolveChallenge(s.t.Context(), session, s.url+"/", html)
}

func TestCloudflareClearsAChallengePage(t *testing.T) {
	s := newCFServer(t)
	s.challengeSite()

	clearance, err := s.clearChallengePage(s.workflows())
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"__cf_bm": "bm1", "cf_clearance": "clear1"}; !reflect.DeepEqual(clearance.Cookies, want) {
		t.Errorf("cookies: got %v, want %v", clearance.Cookies, want)
	}
	if clearance.Body != "<html>welcome</html>" || clearance.Browser.UserAgent != cfUserAgent(157) {
		t.Errorf("got %+v", clearance)
	}
	s.wantHits(map[string]int{
		"GET " + cfChallengeScriptPath: 1, "POST /flow/1 enc-2": 1, "POST /flow/1 enc-8": 1,
		"GET /turnstile": 1, "POST /flow/2 enc-4": 1, "POST /flow/2 enc-6": 1, "POST /flow/2 enc-7": 0,
		"GET /probe/status": 1, "GET /probe/image.png": 1, "GET /probe/token": 1, "POST /{$}": 1,
	})
}

func TestCloudflareRunsTheClickStepForALongBigArrayReply(t *testing.T) {
	s := newCFServer(t)
	s.bigArrayReply = strings.Repeat("x", 12_000)
	s.challengeSite()

	if _, err := s.clearChallengePage(s.workflows()); err != nil {
		t.Fatal(err)
	}
	s.wantHits(map[string]int{"POST /flow/2 enc-7": 1, "POST /{$}": 1})
}

func TestCloudflareReportsARejectedSubmission(t *testing.T) {
	s := newCFServer(t)
	s.verdictStatus, s.verdictBody = http.StatusForbidden, "<html><title>Just a moment...</title></html>"
	s.challengeSite()

	clearance, err := s.clearChallengePage(s.workflows())
	if !errors.Is(err, ext.ErrCloudflare) || !strings.Contains(err.Error(), "not cleared") {
		t.Errorf("want a run that was not cleared, got %+v, %v", clearance, err)
	}
}

func TestCloudflareLeavesTheBodyOfARedirectingSubmissionEmpty(t *testing.T) {
	s := newCFServer(t)
	s.verdictStatus, s.verdictBody = http.StatusFound, "moved"
	s.challengeSite()

	clearance, err := s.clearChallengePage(s.workflows())
	if err != nil || clearance.Body != "" || clearance.Cookies["cf_clearance"] != "clear1" {
		t.Errorf("got %+v, %v", clearance, err)
	}
}

// -- JSD pages ---------------------------------------------------------------

// jsdSubmission is step 11's answer for cfJSDPage.
func (s *cfServer) jsdSubmission() map[string]any {
	return map[string]any{"finally_url": s.url + cfJSDSubmitPath, "encodePayload": "jsd-payload"}
}

func TestCloudflareClearsAJSDPage(t *testing.T) {
	s := newCFServer(t)
	s.answer(1, nil, cfIdentity(157), 1)
	// The whole task, so a field the step does not take fails the match.
	s.answerExact(map[string]any{
		"type":                   "CloudFlareTaskProxyless",
		"step":                   11,
		"sec_ch_ua_full_version": `"157.0.0.0"`,
		"jsd_page": map[string]any{
			"params_r":    "ray9",
			"params_t":    "MTcz",
			"params_api":  false,
			"script_text": cfEncode("jsd-script"),
		},
		"websiteURL":   s.url + "/",
		"is_precursor": false,
	}, s.jsdSubmission(), 1)

	session := cfSession(t)
	clearance, err := s.workflows().SolveChallenge(t.Context(), session, s.url+"/", cfJSDPage)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"cf_clearance": "clear-jsd"}; !reflect.DeepEqual(clearance.Cookies, want) {
		t.Errorf("cookies: got %v, want %v", clearance.Cookies, want)
	}
	if clearance.Body != "" {
		t.Errorf("a JSD run has no body, got %q", clearance.Body)
	}
	// The session keeps the cookies too.
	cookies, err := session.GetCookies(s.url + "/")
	if err != nil || len(cookies) != 1 || cookies[0].Name != "cf_clearance" || cookies[0].Value != "clear-jsd" {
		t.Errorf("the session holds %v, %v", cookies, err)
	}
	s.wantHits(map[string]int{
		"GET /cdn-cgi/challenge-platform/scripts/jsd/main.js": 1,
		"GET " + cfJSDScriptPath:                              1,
		"POST " + cfJSDSubmitPath:                             1,
	})
}

// redirectJSDTo makes the JSD script redirect to location.
func (s *cfServer) redirectJSDTo(location string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jsdLocation = location
}

// elsewhere is path on the local server under a host name other than the one
// the site uses: another origin, yet a request there still reaches the server.
func (s *cfServer) elsewhere(path string) string {
	return "localhost" + strings.TrimPrefix(s.url, "http://127.0.0.1") + path
}

func TestCloudflareSendsNothingWhenAChallengePageAimsItsScriptOffTheSite(t *testing.T) {
	s := newCFServer(t)
	s.answer(1, nil, cfIdentity(157), 1)
	// Appended to the origin as text, this would make it userinfo.
	page := strings.Replace(cfChallengePage, cfChallengeScriptPath+"?ray=ray123", "@"+s.elsewhere("/internal"), 1)

	clearance, err := s.workflows().SolveChallenge(t.Context(), cfSession(t), s.url+"/", page)
	if clearance != nil || !errors.Is(err, ext.ErrCloudflare) ||
		!strings.Contains(err.Error(), "challenge script address is not a path") {
		t.Errorf("want the script address refused, got %+v, %v", clearance, err)
	}
	// No answer is prepared past step 1, so any later step would have failed the test.
	s.wantHits(map[string]int{"GET /internal": 0, "GET " + cfChallengeScriptPath: 0})
}

func TestCloudflareDoesNotFollowAJSDRedirectOffTheSite(t *testing.T) {
	s := newCFServer(t)
	s.answer(1, nil, cfIdentity(157), 1)
	internal := s.elsewhere("/internal")
	locations := []string{
		"http://" + internal,
		"//" + internal,
		s.url + "@" + internal,
		strings.Replace(s.url, "http://", "https://", 1) + "/internal",
		"http://127.0.0.1:1/internal",
	}
	cf, session := s.workflows(), cfSession(t)
	for _, location := range locations {
		t.Run(location, func(t *testing.T) {
			s.redirectJSDTo(location)
			clearance, err := cf.SolveChallenge(t.Context(), session, s.url+"/", cfJSDPage)
			if clearance != nil || !errors.Is(err, ext.ErrCloudflare) ||
				!strings.Contains(err.Error(), "redirects off the site's origin") {
				t.Errorf("want the redirect refused, got %+v, %v", clearance, err)
			}
		})
	}
	// No answer is prepared for step 11, so running it would have failed the test.
	s.wantHits(map[string]int{"GET /internal": 0})
}

func TestCloudflareFollowsAnAbsoluteJSDRedirectOnTheSite(t *testing.T) {
	s := newCFServer(t)
	s.redirectJSDTo(s.url + cfJSDScriptPath)
	s.answer(1, nil, cfIdentity(157), 1)
	s.answer(11, map[string]any{"jsd_page": map[string]any{
		"params_r": "ray9", "params_t": "MTcz", "params_api": false, "script_text": cfEncode("jsd-script"),
	}}, s.jsdSubmission(), 1)

	if _, err := s.workflows().SolveChallenge(t.Context(), cfSession(t), s.url+"/", cfJSDPage); err != nil {
		t.Fatal(err)
	}
	s.wantHits(map[string]int{"GET " + cfJSDScriptPath: 1, "POST " + cfJSDSubmitPath: 1})
}

func TestCloudflareSpendsNothingOnAPageWithoutAChallenge(t *testing.T) {
	s := newCFServer(t)

	clearance, err := s.workflows().SolveChallenge(t.Context(), cfSession(t), s.url+"/", "<html>ok</html>")
	if clearance != nil || err != nil {
		t.Errorf("want nil and nil, got %+v, %v", clearance, err)
	}
	// No answer is prepared, so any step would have failed the test.
}

func TestCloudflareWorkflowsPresentTheBrowserOfOneStep1(t *testing.T) {
	s := newCFServer(t)
	s.answer(1, nil, cfIdentity(157), 1)
	s.answer(11, nil, s.jsdSubmission(), 2)

	cf := s.workflows()
	browser, err := cf.Browser(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	session := cfSession(t)
	for run := range 2 {
		clearance, err := cf.SolveChallenge(t.Context(), session, s.url+"/", cfJSDPage)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if clearance.Browser != browser {
			t.Errorf("run %d presented %+v, want %+v", run, clearance.Browser, browser)
		}
	}
}

func TestCloudflareDropsARetiredBrowserAndReturnsTheError(t *testing.T) {
	s := newCFServer(t)
	s.answer(1, nil, cfIdentity(157), 1)
	s.answer(1, nil, cfIdentity(158), 1)
	s.refuse("step 11 as Chrome 157",
		s.stepMatcher(11, map[string]any{"sec_ch_ua_full_version": `"157.0.0.0"`}),
		"Cloudflare_UA_NOT_SUPPORTED", 1)
	s.answer(11, map[string]any{"sec_ch_ua_full_version": `"158.0.0.0"`}, s.jsdSubmission(), 1)

	cf := s.workflows()
	session := cfSession(t)
	_, err := cf.SolveChallenge(t.Context(), session, s.url+"/", cfJSDPage)
	if !refusedWith(err, "Cloudflare_UA_NOT_SUPPORTED") {
		t.Fatalf("want the refusal, got %v", err)
	}
	// The page and the session are the caller's, so the run is not retried,
	// but the next browser comes from a new step 1, and a run with it passes.
	browser, err := cf.Browser(t.Context())
	if err != nil || browser.UserAgent != cfUserAgent(158) {
		t.Fatalf("got %+v, %v", browser, err)
	}
	clearance, err := cf.SolveChallenge(t.Context(), session, s.url+"/", cfJSDPage)
	if err != nil || clearance.Browser.UserAgent != cfUserAgent(158) {
		t.Errorf("got %+v, %v", clearance, err)
	}
}

func TestCloudflareRejectsAnUnusableAddressBeforeAnyTask(t *testing.T) {
	s := newCFServer(t)
	cf := s.workflows()
	session := cfSession(t)

	_, challenge := cf.SolveChallenge(t.Context(), session, "example.com/login", cfJSDPage)
	_, turnstile := cf.SolveTurnstileChallenge(t.Context(), session, "ftp://example.com/", "0x4AAA", "", "")
	for _, err := range []error{challenge, turnstile} {
		if !errors.Is(err, ext.ErrCloudflare) || !strings.Contains(err.Error(), "websiteURL") {
			t.Errorf("want an error naming websiteURL, got %v", err)
		}
	}
}

func TestCloudflareNeedsItsConstructorAndASession(t *testing.T) {
	var zero ext.Cloudflare
	if _, err := zero.Browser(t.Context()); !errors.Is(err, ext.ErrCloudflare) {
		t.Errorf("a zero Cloudflare: got %v", err)
	}
	cf := ext.NewCloudflare(newCFServer(t).client(nil))
	if _, err := cf.SolveChallenge(t.Context(), nil, "https://example.com/", cfJSDPage); !errors.Is(err, ext.ErrCloudflare) {
		t.Errorf("a nil session: got %v", err)
	}
	if _, err := cf.SolveTurnstileChallenge(t.Context(), nil, cfWidgetPage, "0x4AAA", "", ""); !errors.Is(err, ext.ErrCloudflare) {
		t.Errorf("a nil session: got %v", err)
	}
}

// -- Standalone Turnstile ----------------------------------------------------

// turnstilePagePath matches the path of the widget's page at Turnstile version
// version.
func turnstilePagePath(version string) string {
	return `/cdn-cgi/challenge-platform/h/` + regexp.QuoteMeta(version) +
		`/turnstile/f/av0/rch/[a-z0-9]{5}/0x4AAA/light/fbE/new/normal`
}

// turnstileScenario is how a Turnstile run behaves at the probes.
type turnstileScenario struct {
	// version is the Turnstile version step 10 names.
	version string
	// tokenURL is where step 5 points the token probe.
	tokenURL string
	// okToken is what step 6 should receive as ok_token.
	okToken string
	// completes is whether the run gets past the probes to step 8.
	completes bool
	// runs is how many runs the answers serve.
	runs int
}

// completing is a run that gets through the probes to step 8, at Turnstile
// version version, with a token probe this server answers.
func (s *cfServer) completing(version string) turnstileScenario {
	return turnstileScenario{version: version, tokenURL: s.url + "/probe/token", okToken: "peek", completes: true, runs: 1}
}

// turnstileSite prepares every API step of a Turnstile run.
func (s *cfServer) turnstileSite(scenario turnstileScenario) {
	url := s.url
	later := 0
	if scenario.completes {
		later = scenario.runs
	}
	script := map[string]any{
		"payload":         map[string]any{"s": 4},
		"second_flow_url": url + "/flow/2",
		"TurnstilecH":     "ts-ch",
		"encodePayload":   "enc-4",
	}
	pageURL := regexp.MustCompile(`^` + regexp.QuoteMeta(url) + turnstilePagePath(scenario.version) + `\?lang=auto$`)
	stepFour := s.stepMatcher(4, map[string]any{
		"action":         "login",
		"cdata":          "",
		"turnstile_page": cfEncode(cfTurnstilePage),
		"websiteURL":     cfWidgetPage,
	})

	s.answer(1, nil, cfIdentity(157), 1)
	s.answer(10, nil, map[string]any{"now_version": scenario.version}, 1)
	s.add("step 4 at version "+scenario.version, func(task map[string]any) bool {
		page, _ := task["first_flow_data_5s_turnPageUrl"].(string)
		_, challenge := task["main_body"]
		return stepFour(task) && pageURL.MatchString(page) && !challenge
	}, `{"errorId":0,"status":"ready","solution":`+string(mustJSON(s.t, script))+`}`, scenario.runs)
	s.answer(5, map[string]any{"turnstile_first_flow": "turnstile-flow-reply", "turnstile_script": script},
		map[string]any{
			"payload":    map[string]any{"s": 5},
			"token_url":  scenario.tokenURL,
			"status_url": url + "/probe/status",
			"socket":     false,
			"png_url":    url + "/probe/image.png",
		}, scenario.runs)
	s.answer(6, map[string]any{
		"turnstile_first_flow_data_payload": map[string]any{"s": 5},
		"png_base64":                        cfEncode(cfPNG),
		"ok_token":                          scenario.okToken,
		"status":                            "status_200",
		"turnstile_script_payload":          map[string]any{"s": 4},
	}, map[string]any{"payload": map[string]any{"s": 6}, "encodePayload": "enc-6"}, later)
	// The whole task, so a challenge payload sneaking in fails the match.
	s.answerExact(map[string]any{
		"type":                     "CloudFlareTaskProxyless",
		"step":                     8,
		"small_flow":               "big-array-reply",
		"is_click":                 false,
		"turnstile_script_payload": map[string]any{"s": 4},
		"big_array_payload":        map[string]any{"s": 6},
	}, map[string]any{"encodePayload": "0.token-value"}, later)
}

// refusedPage refuses step 4 on the widget's page at Turnstile version version
// with code.
func (s *cfServer) refusedPage(version, code string) {
	marker := "/h/" + version + "/turnstile/"
	stepFour := s.stepMatcher(4, nil)
	s.refuse("step 4 at version "+version, func(task map[string]any) bool {
		page, _ := task["first_flow_data_5s_turnPageUrl"].(string)
		return stepFour(task) && strings.Contains(page, marker)
	}, code, 1)
}

// mustJSON encodes value.
func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// solveWidget runs the Turnstile workflow on the test widget.
func solveWidget(t *testing.T, cf *ext.Cloudflare, session *lkrequest.Session) (*ext.CloudflareTurnstileToken, error) {
	t.Helper()
	return cf.SolveTurnstileChallenge(t.Context(), session, cfWidgetPage, "0x4AAA", "login", "")
}

func TestCloudflareTurnstileReturnsTheStep8Token(t *testing.T) {
	s := newCFServer(t)
	s.turnstileSite(s.completing("b"))

	token, err := solveWidget(t, s.workflows(), cfSession(t))
	if err != nil {
		t.Fatal(err)
	}
	if token.Token != "0.token-value" || token.Browser.UserAgent != cfUserAgent(157) {
		t.Errorf("got %+v", token)
	}
	s.wantHits(map[string]int{
		"GET /cdn-cgi/challenge-platform/h/{version}/turnstile/": 1,
		"POST /flow/2 enc-4": 1, "POST /flow/2 enc-6": 1, "POST /flow/2 enc-7": 0,
		"GET /probe/status": 1, "GET /probe/image.png": 1, "GET /probe/token": 1,
	})
}

// step8Gap is how long after the big-array reply step 8 was asked.
func (s *cfServer) step8Gap() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastAt["step 8"].Sub(s.lastAt["POST /flow/2 enc-6"])
}

// TestCloudflareChallengePageWaitsBeforeStep8 checks that a challenge page
// pauses after the big-array reply, right before step 8.
func TestCloudflareChallengePageWaitsBeforeStep8(t *testing.T) {
	s := newCFServer(t)
	const pause = 200 * time.Millisecond
	*ext.SmallFlowDelay = pause
	s.challengeSite()

	if _, err := s.clearChallengePage(s.workflows()); err != nil {
		t.Fatal(err)
	}
	if gap := s.step8Gap(); gap < pause {
		t.Errorf("step 8 was asked %v after the big-array reply, want at least %v", gap, pause)
	}
}

// TestCloudflareTurnstileGoesStraightToStep8 checks that a standalone Turnstile
// does not pause before step 8.
func TestCloudflareTurnstileGoesStraightToStep8(t *testing.T) {
	s := newCFServer(t)
	const pause = time.Second
	*ext.SmallFlowDelay = pause
	s.turnstileSite(s.completing("b"))

	if _, err := solveWidget(t, s.workflows(), cfSession(t)); err != nil {
		t.Fatal(err)
	}
	if gap := s.step8Gap(); gap >= pause {
		t.Errorf("step 8 was asked %v after the big-array reply, want no pause", gap)
	}
}

func TestCloudflareTurnstileFinishesWithoutTheTokenProbe(t *testing.T) {
	s := newCFServer(t)
	scenario := s.completing("b")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	scenario.tokenURL = "http://" + listener.Addr().String() + "/probe/token"
	_ = listener.Close()
	scenario.okToken = ""
	s.turnstileSite(scenario)

	token, err := solveWidget(t, s.workflows(), cfSession(t))
	if err != nil || token.Token != "0.token-value" {
		t.Errorf("got %+v, %v", token, err)
	}
}

func TestCloudflareTurnstileFailsOnAProbeImageThatIsNotAPNG(t *testing.T) {
	s := newCFServer(t)
	s.imageType = "text/html; charset=utf-8"
	scenario := s.completing("b")
	scenario.completes = false
	s.turnstileSite(scenario)

	_, err := solveWidget(t, s.workflows(), cfSession(t))
	if !errors.Is(err, ext.ErrCloudflare) || !strings.Contains(err.Error(), "text/html") {
		t.Errorf("want an image failure, got %v", err)
	}
}

func TestCloudflareAsksSteps1And10OncePerValue(t *testing.T) {
	s := newCFServer(t)
	scenario := s.completing("b")
	scenario.runs = 4
	s.turnstileSite(scenario)

	cf := s.workflows()
	sessions := make([]*lkrequest.Session, scenario.runs)
	for index := range sessions {
		sessions[index] = cfSession(t)
	}
	// Runs at the same moment still pay for one step 1 and one step 10.
	var wait sync.WaitGroup
	for _, session := range sessions {
		wait.Go(func() {
			token, err := cf.SolveTurnstileChallenge(t.Context(), session, cfWidgetPage, "0x4AAA", "login", "")
			if err != nil || token.Token != "0.token-value" {
				t.Errorf("got %+v, %v", token, err)
			}
		})
	}
	wait.Wait()
}

func TestCloudflareReplacesARetiredTurnstileVersionAndRetriesOnce(t *testing.T) {
	s := newCFServer(t)
	// Answers are used in the order they were added, each until it has its
	// hits: step 10 names `a` first, and turnstileSite has it name `b` next.
	s.answer(10, nil, map[string]any{"now_version": "a"}, 1)
	s.refusedPage("a", "Cloudflare_TURNSTILE_VERSION_NOT_SUPPORTED")
	// Its step 1 expects one call: the retry keeps the browser.
	s.turnstileSite(s.completing("b"))

	token, err := solveWidget(t, s.workflows(), cfSession(t))
	if err != nil || token.Token != "0.token-value" {
		t.Errorf("got %+v, %v", token, err)
	}
}

func TestCloudflareDropsATurnstileVersionRefusedOnTheRetryToo(t *testing.T) {
	s := newCFServer(t)
	// Step 10 names `a`, then `b`, and turnstileSite has it name `c` last.
	for _, version := range []string{"a", "b"} {
		s.answer(10, nil, map[string]any{"now_version": version}, 1)
		s.refusedPage(version, "Cloudflare_TURNSTILE_VERSION_NOT_SUPPORTED")
	}
	s.turnstileSite(s.completing("c"))

	cf := s.workflows()
	session := cfSession(t)
	if _, err := solveWidget(t, cf, session); !refusedWith(err, "Cloudflare_TURNSTILE_VERSION_NOT_SUPPORTED") {
		t.Fatalf("want the refusal, got %v", err)
	}
	// One retry, not a loop; and the next run starts from a new step 10.
	token, err := solveWidget(t, cf, session)
	if err != nil || token.Token != "0.token-value" {
		t.Errorf("got %+v, %v", token, err)
	}
}

func TestCloudflareDropsARetiredBrowserInATurnstileRun(t *testing.T) {
	s := newCFServer(t)
	s.answer(1, nil, cfIdentity(157), 1)
	s.answer(1, nil, cfIdentity(158), 1)
	s.answer(10, nil, map[string]any{"now_version": "b"}, 1)
	s.refusedPage("b", "Cloudflare_UA_NOT_SUPPORTED")

	cf := s.workflows()
	if _, err := solveWidget(t, cf, cfSession(t)); !refusedWith(err, "Cloudflare_UA_NOT_SUPPORTED") {
		t.Fatalf("want the refusal, got %v", err)
	}
	// Not retried, and the Turnstile version stays kept, but the browser is
	// asked for again.
	browser, err := cf.Browser(t.Context())
	if err != nil || browser.UserAgent != cfUserAgent(158) {
		t.Errorf("got %+v, %v", browser, err)
	}
	if version, err := ext.KeptTurnstileVersion(t.Context(), cf); err != nil || version != "b" {
		t.Errorf("got %q, %v", version, err)
	}
}

func TestCloudflareLogsAFailedStepWithItsNumber(t *testing.T) {
	s := newCFServer(t)
	s.answer(1, nil, cfIdentity(157), 1)
	s.answer(10, nil, map[string]any{"now_version": "b"}, 1)
	s.refusedPage("b", "ERROR_SERVICE_UNAVAILABLE")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	cf := ext.NewCloudflare(s.client(logger))
	ext.SetChallengesOrigin(cf, s.url)

	if _, err := solveWidget(t, cf, cfSession(t)); !refusedWith(err, "ERROR_SERVICE_UNAVAILABLE") {
		t.Fatalf("want the refusal, got %v", err)
	}
	// The error does not say which step it came from; the log does, once.
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "cloudflare step failed") ||
		!strings.Contains(lines[0], "step=4") || !strings.Contains(lines[0], "ERROR_SERVICE_UNAVAILABLE") {
		t.Errorf("got %q", lines)
	}
}
