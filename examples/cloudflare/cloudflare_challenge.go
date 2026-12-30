//go:build ignore

// Clear a Cloudflare challenge on a page you fetch, through your own session.
//
// Task type: `CloudFlareTaskProxyless` (every step run inside the call)
//
// Fetch the page through your lkrequest session as the browser the service
// names, then hand the session, the address and the page to the call. A
// challenge page or a JSD page is told apart from the page itself. The cookies
// the call earns stay in the session, so keep using it for the site.
//
// The ext package runs on darwin/arm64, linux/amd64 and windows/amd64.
//
//	EZCAPTCHA_PROXY=http://user:pass@host:port \
//	  go run examples/cloudflare/cloudflare_challenge.go
package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"

	"github.com/EZXLabs/ezcapsolver-go"
	"github.com/EZXLabs/ezcapsolver-go/ext"
	"github.com/EZXLabs/lkrequest-go/lkrequest"
)

const websiteURL = "https://example.com/"

func main() {
	ctx := context.Background()

	// The TLS fingerprint has to match the Chrome version in the User-Agent the
	// service names (Chrome 157 here). Redirects stay off: the flow reads some
	// of them itself.
	browserClient, err := lkrequest.NewClientBuilder().SetPreset("chrome_157").Build()
	if err != nil {
		log.Fatal(err)
	}
	defer browserClient.Close()
	builder := lkrequest.NewSessionBuilder(browserClient).DisableRedirects()
	if proxy := os.Getenv("EZCAPTCHA_PROXY"); proxy != "" {
		builder = builder.SetProxy(proxy)
	}
	session, err := builder.Build()
	if err != nil {
		log.Fatal(err)
	}
	defer session.Close()

	// Show the SDK's logs, down to every step of the flow. Lower the level to
	// ezcapsolver.LevelTrace to add request and response bodies.
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	client, err := ezcapsolver.NewClient(
		ezcapsolver.WithClientKey("YOUR_API_KEY"),
		ezcapsolver.WithLogger(logger),
	)
	if err != nil {
		log.Fatal(err)
	}
	// Build one per client and share it: it keeps the browser step 1 names.
	cloudflare := ext.NewCloudflare(client)
	browser, err := cloudflare.Browser(ctx)
	if err != nil {
		log.Fatal(err)
	}
	headers := [][2]string{
		{"sec-ch-ua", browser.SecChUa},
		{"sec-ch-ua-mobile", "?0"},
		{"sec-ch-ua-full-version", browser.SecChUaFullVersion},
		{"sec-ch-ua-arch", `"x86"`},
		{"sec-ch-ua-platform", `"Windows"`},
		{"sec-ch-ua-platform-version", browser.SecChUaPlatformVersion},
		{"sec-ch-ua-model", `""`},
		{"sec-ch-ua-bitness", `"64"`},
		{"sec-ch-ua-full-version-list", browser.SecChUaFullVersionList},
		{"upgrade-insecure-requests", "1"},
		{"user-agent", browser.UserAgent},
		{"accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/jxl," +
			"image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"},
		{"sec-fetch-site", "none"},
		{"sec-fetch-mode", "navigate"},
		{"sec-fetch-user", "?1"},
		{"sec-fetch-dest", "document"},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", browser.AcceptLanguage},
		{"priority", "u=0, i"},
	}
	// Fetch the target site page, sending the headers in this order: a Chrome
	// preset would otherwise reorder them.
	request := session.Get(websiteURL)
	for _, header := range headers {
		request = request.AddHeader(header[0], header[1])
	}
	for _, header := range headers {
		request = request.AddHeaderOrder(header[0])
	}
	page, err := request.SetTimeout(30_000).SendWithContext(ctx)
	if err != nil {
		log.Fatal(err)
	}
	html := page.String()
	page.Close()

	// Solve task challenges
	clearance, err := cloudflare.SolveChallenge(ctx, session, websiteURL, html)
	if err != nil {
		log.Fatal(err)
	}
	if clearance == nil {
		fmt.Println("Challenge:  none on this page")
	} else {
		fmt.Printf("Cookies:    %v\n", clearance.Cookies)
		fmt.Printf("User-Agent: %s\n", clearance.Browser.UserAgent)
		fmt.Printf("Body:       %.100s\n", clearance.Body)
	}

	balance, err := client.Balance(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Balance:    %v\n", balance)
}
