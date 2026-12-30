//go:build ignore

// Get the token of a standalone Cloudflare Turnstile challenge, through your own
// session.
//
// Task type: `CloudFlareTaskProxyless` (every step run inside the call)
//
// The service never visits the site, and the SDK does not open sessions. You
// build the lkrequest client and session: the client with the TLS fingerprint
// of the browser the service names, the session through EZCAPTCHA_PROXY when it
// is set and with redirects off. The call loads and works through the widget on
// Cloudflare with it. Submit the token with the same browser's headers.
//
// The ext package runs on darwin/arm64, linux/amd64 and windows/amd64.
//
//	go run examples/cloudflare/cloudflare_turnstile_challenge.go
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

func main() {
	ctx := context.Background()

	// Your own lkrequest client. Its fingerprint has to match the Chrome version
	// in the User-Agent the service names: Chrome 157 here.
	browserClient, err := lkrequest.NewClientBuilder().SetPreset("chrome_157").Build()
	if err != nil {
		log.Fatal(err)
	}
	defer browserClient.Close()
	// Redirects stay off, as the workflows expect.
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
	// Build one per client and share it: it keeps what steps 1 and 10 name.
	cloudflare := ext.NewCloudflare(client)
	token, err := cloudflare.SolveTurnstileChallenge(ctx, session,
		"https://example.com/login",
		"0x4AAAAAAA...",
		// The widget's action and cdata; pass an empty string for one it does
		// not set.
		"login", "",
	)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Token:      %.64s...\n", token.Token)
	fmt.Printf("User-Agent: %s\n", token.Browser.UserAgent)

	balance, err := client.Balance(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Balance:    %v\n", balance)
}
