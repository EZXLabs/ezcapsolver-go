package cloudflare

import (
	"strings"
	"testing"
)

func TestAURLWithoutAPathGetsASlash(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com":         "https://example.com/",
		"https://example.com?x=1":     "https://example.com/?x=1",
		"https://example.com/a?b=1#f": "https://example.com/a?b=1#f",
		"HTTPS://Example.COM:443/A":   "https://example.com/A",
		"http://example.com:080/":     "http://example.com/",
		"https://example.com:8443":    "https://example.com:8443/",
	} {
		site, err := ParseSiteAddress(raw, "websiteURL")
		if err != nil || site.WebsiteURL() != want {
			t.Errorf("%s: got %q, %v; want %q", raw, site.WebsiteURL(), err, want)
		}
	}
}

func TestTheOriginFollowsTheBrowserRules(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com:443/x":    "https://example.com",
		"http://example.com:8080/":     "http://example.com:8080",
		"https://b\u00fccher.example/": "https://xn--bcher-kva.example",
		"https://B\u00dcCHER.example/": "https://xn--bcher-kva.example",
		"http://[::1]:8080/":           "http://[::1]:8080",
		"http://127.0.0.1:80/":         "http://127.0.0.1",
		"https://my_host.example/":     "https://my_host.example",
		"https://user:pass@x.test/":    "https://x.test",
	} {
		site, err := ParseSiteAddress(raw, "websiteURL")
		if err != nil || site.Origin() != want {
			t.Errorf("%s: got %q, %v; want %q", raw, site.Origin(), err, want)
		}
	}
}

func TestOnlyHTTPURLsAreAccepted(t *testing.T) {
	for _, raw := range []string{
		"ftp://example.com/",
		"not a url",
		"example.com/login",
		"https:///path",
		"https://example.com:99999/",
		"http://exa mple.com/",
		"mailto:someone@example.com",
	} {
		if _, err := ParseSiteAddress(raw, "websiteURL"); err == nil || !strings.Contains(err.Error(), "websiteURL") {
			t.Errorf("%q: want an error naming the field, got %v", raw, err)
		}
	}
}

func TestTheSubmitRefererCarriesTheChallengeToken(t *testing.T) {
	const token = "__cf_chl_tk=tk"
	for raw, want := range map[string]string{
		"https://example.com/login#top": "https://example.com/login?__cf_chl_tk=tk",
		"https://example.com/?a=1":      "https://example.com/?a=1&__cf_chl_tk=tk",
		"https://example.com":           "https://example.com/?__cf_chl_tk=tk",
	} {
		site, err := ParseSiteAddress(raw, "websiteURL")
		if err != nil {
			t.Fatal(err)
		}
		if got := site.SubmitReferer(token); got != want {
			t.Errorf("%s: got %q, want %q", raw, got, want)
		}
		// The page address itself keeps its fragment.
		if strings.Contains(raw, "#") && !strings.HasSuffix(site.WebsiteURL(), "#top") {
			t.Errorf("%s: the fragment went missing from %q", raw, site.WebsiteURL())
		}
	}
}

func TestTheTurnstilePageURLMatchesTheTemplate(t *testing.T) {
	want := "https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/b/turnstile/f/av0/rch/ab12z/0x4AAA/light/fbE/new/normal?lang=auto"
	if got := TurnstilePageURL(ChallengesOrigin, "b", "ab12z", "0x4AAA"); got != want {
		t.Errorf("got %s", got)
	}
}

func TestRandomSegmentsAreFiveLowercaseAlphanumerics(t *testing.T) {
	seen := map[string]bool{}
	for range 8 {
		segment := RandomSegment()
		if len(segment) != segmentLength || strings.Trim(segment, segmentAlphabet) != "" {
			t.Errorf("got %q", segment)
		}
		seen[segment] = true
	}
	if len(seen) < 2 {
		t.Errorf("eight segments were all the same: %v", seen)
	}
}
