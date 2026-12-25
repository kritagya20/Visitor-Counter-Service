package visits

import (
	"strings"
	"testing"
)

func TestIsBot(t *testing.T) {
	for _, word := range []string{
		"bot", "crawl", "spider", "slurp", "headless", "lighthouse", "preview", "facebookexternalhit",
		"curl/", "wget/", "python-requests", "go-http-client",
	} {
		for _, signature := range []string{word, strings.ToUpper(word), word + " 1.0", "Mozilla/5.0 (" + word + ") Safari", "Mozilla/5.0 " + word} {
			if !IsBot(signature) {
				t.Errorf("%q was not recognised", signature)
			}
		}
	}
	for _, signature := range []string{
		"", "   ",
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
		"Mozilla/5.0 (Linux; Android 9; CUBOT X30) Googlebot/2.1",
		strings.Repeat("Mozilla/5.0 ", 5000) + "bot",
	} {
		if !IsBot(signature) {
			t.Errorf("%.80q was not recognised", signature)
		}
	}
	for _, signature := range []string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36 Edg/143.0.0.0",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:146.0) Gecko/20100101 Firefox/146.0",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Mobile/15E148 Safari/604.1",
		"Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/29.0 Chrome/136.0.0.0 Mobile Safari/537.36",
		"Mozilla/5.0 (Linux; Android 9; CUBOT X30) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36",
	} {
		if IsBot(signature) {
			t.Errorf("%q was taken for a bot", signature)
		}
	}
}
