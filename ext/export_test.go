package ext

import "context"

// SetChallengesOrigin points the standalone Turnstile pages of c at origin, so
// the tests can serve them.
func SetChallengesOrigin(c *Cloudflare, origin string) { c.challengesOrigin = origin }

// KeptTurnstileVersion is the Turnstile version c keeps, asking step 10 the
// first time.
func KeptTurnstileVersion(ctx context.Context, c *Cloudflare) (string, error) {
	version, err := c.keptTurnstileVersion(ctx)
	if err != nil {
		return "", err
	}
	return *version, nil
}
