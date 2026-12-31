package ext_test

// What the Cloudflare challenge workflow adds to the reference flow: a page
// must not aim the caller's session off its site. The workflows themselves have
// no tests, because they follow the reference flow, which changes often.
//
// One local server stands in for the site and the EzCaptchaSolver API, and a
// second one for another host a page may name. The browser side runs on the
// real lkrequest library.

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/EZXLabs/ezcapsolver-go"
	"github.com/EZXLabs/ezcapsolver-go/ext"
	"github.com/EZXLabs/lkrequest-go/lkrequest"
)

const (
	cfScriptPath    = "/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1?ray=8f00aa11"
	cfHistoryPath   = "/?__cf_chl_rt_tk=tok"
	cfJSDPage       = "<html><script>window.__CF$cv$params={r:'8f00aa11',t:'MTcwMA=='};</script></html>"
	cfMainJSPath    = "/cdn-cgi/challenge-platform/scripts/jsd/main.js?ray=8f00aa11"
	cfJSDScriptPath = "/cdn-cgi/challenge-platform/h/b/scripts/jsd/1a2b3c/main.js"
)

// cfBrowser is the browser step 1 names.
var cfBrowser = map[string]string{
	"user_agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36",
	"sec_ch_ua":                   `"Chromium";v="157", "Google Chrome";v="157"`,
	"sec_ch_ua_full_version":      "157.0.7000.100",
	"sec_ch_ua_full_version_list": `"Chromium";v="157.0.7000.100"`,
	"accept_language":             "en-US,en;q=0.9",
	"sec_ch_ua_platform_version":  `"19.0.0"`,
}

// cfOffSiteAddresses leave the site once appended to it, or once a URL parser
// reads them. HOST stands for the other host.
var cfOffSiteAddresses = []string{
	"@HOST/v2/keys",
	":1@HOST/v2/keys",
	"\t@HOST/v2/keys",
	".attacker.example/x",
	"attacker.example/x",
	":8080/x",
	"//HOST/v2/keys",
	`/\HOST/v2/keys`,
	"/\t/HOST/v2/keys",
	"http://HOST/v2/keys",
}

// cfPage is what the site answers on a path: status, 200 when left out, with
// location as its Location header when set, and body.
type cfPage struct {
	status   int
	location string
	body     string
}

// cfWorld is the two servers, and what they were sent.
type cfWorld struct {
	t *testing.T
	// site is the site's origin, such as http://127.0.0.1:41234.
	site string
	// siteHost and otherHost are the site and the other host as host:port.
	siteHost, otherHost string

	mu    sync.Mutex
	pages map[string]cfPage
	// seen and otherSeen are the paths the site and the other host were asked
	// for, queries included.
	seen, otherSeen []string
	// steps are the steps the API was asked to run.
	steps []int
}

// newCFWorld starts the site and the other host. The site serves no page until
// serve adds one; the API names cfBrowser at step 1 and refuses every other
// step.
func newCFWorld(t *testing.T) *cfWorld {
	t.Helper()
	w := &cfWorld{t: t, pages: map[string]cfPage{}}
	site := httptest.NewServer(http.HandlerFunc(w.serveSite))
	t.Cleanup(site.Close)
	other := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		w.mu.Lock()
		w.otherSeen = append(w.otherSeen, request.RequestURI)
		w.mu.Unlock()
		_, _ = io.WriteString(writer, "an internal service")
	}))
	t.Cleanup(other.Close)
	w.site = site.URL
	w.siteHost = strings.TrimPrefix(site.URL, "http://")
	w.otherHost = strings.TrimPrefix(other.URL, "http://")
	return w
}

// serve makes the site answer path, query included, with page.
func (w *cfWorld) serve(path string, page cfPage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pages[path] = page
}

// serveSite answers a request to the site: the API at POST /createSyncTask, and
// the pages serve added at their paths. Any other path is not found.
func (w *cfWorld) serveSite(writer http.ResponseWriter, request *http.Request) {
	if request.Method == http.MethodPost && request.URL.Path == "/createSyncTask" {
		w.answerStep(writer, request)
		return
	}
	w.mu.Lock()
	w.seen = append(w.seen, request.RequestURI)
	page, found := w.pages[request.RequestURI]
	w.mu.Unlock()
	if !found {
		http.NotFound(writer, request)
		return
	}
	if page.location != "" {
		writer.Header().Set("Location", page.location)
	}
	writer.WriteHeader(cmp.Or(page.status, http.StatusOK))
	_, _ = io.WriteString(writer, page.body)
}

// answerStep answers a step: step 1 names cfBrowser, and every other step is
// refused.
func (w *cfWorld) answerStep(writer http.ResponseWriter, request *http.Request) {
	var envelope struct {
		Task struct {
			Step int `json:"step"`
		} `json:"task"`
	}
	if err := json.NewDecoder(request.Body).Decode(&envelope); err != nil {
		w.t.Errorf("the API was sent something that is not JSON: %v", err)
	}
	w.mu.Lock()
	w.steps = append(w.steps, envelope.Task.Step)
	w.mu.Unlock()
	reply := map[string]any{"errorId": 1, "errorCode": "ERROR_TEST", "errorDescription": "refused"}
	if envelope.Task.Step == 1 {
		reply = map[string]any{"errorId": 0, "taskId": "t", "status": "ready", "solution": cfBrowser}
	}
	writer.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(writer).Encode(reply); err != nil {
		w.t.Errorf("answering step %d failed: %v", envelope.Task.Step, err)
	}
}

// fill puts the other host in place of HOST, and the site's host in place of
// SITE.
func (w *cfWorld) fill(address string) string {
	return strings.NewReplacer("HOST", w.otherHost, "SITE", w.siteHost).Replace(address)
}

// solve runs the challenge workflow on page, a page of the site, with a new
// client and session.
func (w *cfWorld) solve(page string) (*ext.CloudflareClearance, error) {
	w.t.Helper()
	client, err := ezcapsolver.NewClient(
		ezcapsolver.WithClientKey("test-client-key"),
		ezcapsolver.WithBaseURLs(w.site, w.site),
	)
	if err != nil {
		w.t.Fatalf("building the client failed: %v", err)
	}
	return ext.NewCloudflare(client).SolveChallenge(w.t.Context(), cfSession(w.t), w.site+"/", page)
}

// wantRequests fails the test unless the site, the other host and the API were
// asked for exactly these, in order.
func (w *cfWorld) wantRequests(seen, otherSeen []string, steps []int) {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Equal(w.seen, seen) {
		w.t.Errorf("the site was asked for %q, want %q", w.seen, seen)
	}
	if !slices.Equal(w.otherSeen, otherSeen) {
		w.t.Errorf("the other host was asked for %q, want %q", w.otherSeen, otherSeen)
	}
	if !slices.Equal(w.steps, steps) {
		w.t.Errorf("the API ran steps %v, want %v", w.steps, steps)
	}
}

// cfSession is a session the way a caller builds one, with redirects off.
func cfSession(t *testing.T) *lkrequest.Session {
	t.Helper()
	client, err := lkrequest.NewClientBuilder().Build()
	if err != nil {
		t.Fatalf("building the lkrequest client failed: %v", err)
	}
	t.Cleanup(client.Close)
	session, err := lkrequest.NewSessionBuilder(client).DisableRedirects().Build()
	if err != nil {
		t.Fatalf("building the session failed: %v", err)
	}
	t.Cleanup(session.Close)
	return session
}

// cfChallengePage is a challenge page naming the two addresses, each as a
// JavaScript string literal.
func cfChallengePage(scriptAddress, historyPath string) string {
	return "<html><script>window._cf_chl_opt={cvId:'3',cZone:'example.com',cType:'managed'," +
		"cRay:'8f00aa11',cH:'h',cUPMDTk:'/?__cf_chl_tk=tok',cFPWv:'b',cITimeS:'1700000000'," +
		"fa:'/?__cf_chl_f_tk=tok',md:'m'};" +
		"var a=document.createElement('script');a.src=" + strconv.Quote(scriptAddress) + ";" +
		"history.replaceState(null,null," + strconv.Quote(historyPath) + ");</script></html>"
}

// cfRefused reports whether err is the API refusing a step.
func cfRefused(err error) bool {
	var refusal *ezcapsolver.APIError
	return errors.As(err, &refusal)
}

func TestCloudflareRefusesAScriptAddressOffTheSite(t *testing.T) {
	for _, address := range cfOffSiteAddresses {
		t.Run(address, func(t *testing.T) {
			w := newCFWorld(t)

			clearance, err := w.solve(cfChallengePage(w.fill(address), cfHistoryPath))
			if clearance != nil || !errors.Is(err, ext.ErrCloudflare) ||
				!strings.Contains(err.Error(), "challenge script address is not a path on the site") {
				t.Errorf("want the script address refused, got %+v, %v", clearance, err)
			}
			w.wantRequests(nil, nil, []int{1})
		})
	}
}

func TestCloudflareRefusesAHistoryPathOffTheSite(t *testing.T) {
	w := newCFWorld(t)

	clearance, err := w.solve(cfChallengePage(cfScriptPath, w.fill("@HOST"+cfHistoryPath)))
	if clearance != nil || !errors.Is(err, ext.ErrCloudflare) ||
		!strings.Contains(err.Error(), "history path is not a path on the site") {
		t.Errorf("want the history path refused, got %+v, %v", clearance, err)
	}
	w.wantRequests(nil, nil, []int{1})
}

func TestCloudflareLoadsAScriptAddressOnTheSite(t *testing.T) {
	w := newCFWorld(t)
	w.serve(cfScriptPath, cfPage{body: "the script"})

	_, err := w.solve(cfChallengePage(cfScriptPath, cfHistoryPath))
	// Step 2 is refused, which ends the run once the script is loaded.
	if !cfRefused(err) {
		t.Errorf("want step 2 refused, got %v", err)
	}
	w.wantRequests([]string{cfScriptPath}, nil, []int{1, 2})
}

func TestCloudflareDoesNotFollowAJSDRedirectOffTheSite(t *testing.T) {
	locations := []string{
		"http://HOST/v2/keys",
		"//HOST/v2/keys",
		"http://SITE@HOST/v2/keys",
		"https://SITE/x",
	}
	for _, location := range locations {
		t.Run(location, func(t *testing.T) {
			w := newCFWorld(t)
			w.serve(cfMainJSPath, cfPage{status: http.StatusFound, location: w.fill(location)})

			clearance, err := w.solve(cfJSDPage)
			if clearance != nil || !errors.Is(err, ext.ErrCloudflare) ||
				!strings.Contains(err.Error(), "the jsd script redirects off the site's origin") {
				t.Errorf("want the redirect refused, got %+v, %v", clearance, err)
			}
			w.wantRequests([]string{cfMainJSPath}, nil, []int{1})
		})
	}
}

func TestCloudflareFollowsAJSDRedirectOnTheSite(t *testing.T) {
	for _, location := range []string{cfJSDScriptPath, "http://SITE" + cfJSDScriptPath} {
		t.Run(location, func(t *testing.T) {
			w := newCFWorld(t)
			w.serve(cfMainJSPath, cfPage{status: http.StatusFound, location: w.fill(location)})
			w.serve(cfJSDScriptPath, cfPage{body: "the script"})

			_, err := w.solve(cfJSDPage)
			// Step 11 is refused, which ends the run once the script is loaded.
			if !cfRefused(err) {
				t.Errorf("want step 11 refused, got %v", err)
			}
			w.wantRequests([]string{cfMainJSPath, cfJSDScriptPath}, nil, []int{1, 11})
		})
	}
}
