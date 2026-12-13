package dashboard

import (
	"regexp"
	"strings"
	"testing"
)

// Nothing on the page may leave the house: no scripts, styles or fonts from
// elsewhere, and the only fetches are the agent's own /v1/house endpoints.
func TestPageStaysInTheHouse(t *testing.T) {
	page := string(Index())

	for _, tag := range regexp.MustCompile(`<(script|link|img|iframe)\b[^>]*>`).FindAllString(page, -1) {
		// A data: URL (the favicon) is inline: it fetches nothing.
		for _, ref := range regexp.MustCompile(`(?:src|href)="([^"]*)"`).FindAllStringSubmatch(tag, -1) {
			if !strings.HasPrefix(ref[1], "data:") {
				t.Errorf("page loads an outside resource: %s", tag)
			}
		}
	}
	if strings.Contains(page, "@import") || strings.Contains(page, "url(") {
		t.Error("page CSS loads an outside resource")
	}
	for _, m := range regexp.MustCompile(`fetch\(\s*"([^"]*)"`).FindAllStringSubmatch(page, -1) {
		if !strings.HasPrefix(m[1], "/v1/house") {
			t.Errorf("page fetches %q; only /v1/house* is allowed", m[1])
		}
	}
	for _, u := range regexp.MustCompile(`https?://[^\s"'<>`+"`"+`]+`).FindAllString(page, -1) {
		if !strings.Contains(u, ".local") {
			t.Errorf("page names an address outside the house: %s", u)
		}
	}
}

// The trust page names the fingerprint and both downloads, fetches nothing
// from elsewhere, and says what to do when there is no root yet.
func TestTrustPage(t *testing.T) {
	fp := "AB CD EF"
	page := string(Trust(fp, 2))
	for _, want := range []string{fp, `href="/trust/house.mobileconfig"`, `href="/trust/house.crt"`, "Jaggery house root 2", "jag https status"} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q", want)
		}
	}
	if regexp.MustCompile(`<(script|link|img|iframe)\b`).MatchString(page) || strings.Contains(page, "url(") {
		t.Error("the trust page loads something")
	}
	for _, u := range regexp.MustCompile(`https?://[^\s"'<>]+`).FindAllString(page, -1) {
		if !strings.Contains(u, ".local") {
			t.Errorf("the trust page names an address outside the house: %s", u)
		}
	}
	if none := string(Trust("", 0)); !strings.Contains(none, "no certificate yet") || strings.Contains(none, "house.crt") {
		t.Errorf("without a root:\n%s", none)
	}
	if strings.Contains(string(Trust("<b>", 1)), "<b><") {
		t.Error("the fingerprint isn't escaped")
	}
}
