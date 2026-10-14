// Package core - bot / crawler / automation filtering (Evilginx Pro style).
//
// Bots scanning your lure URLs burn them out: they get scanned by
// security crawlers and flagged in URL scanners. This file recognises the
// well-known crawler and automation user-agents so the proxy can block
// them before a session is ever created.
//
// Turn OFF with: BOT_FILTER=0 (also accepts false/off/no).
package core

import (
	"os"
	"strings"
)

// botKeywords are lowercase fragments matched inside the visitor's
// User-Agent. Entries were chosen so that real browser agents (including
// phone brands like "CUBOT" and in-app browsers like WhatsApp or
// Facebook Messenger) never match them.
var botKeywords = []string{
	// search engine crawlers
	"gtm-debug", "googlebot", "bingbot", "yandexbot", "yandexspeller",
	"duckduckbot", "baiduspider", "sogou spider", "exabot", "petalbot",
	// SEO / backlink crawlers
	"ahrefsbot", "semrushbot", "mj12bot", "dotbot", "backlinkcrawler",
	// link-preview fetchers (NOT in-app browsers - those send different agents)
	"facebookexternalhit", "facebookcatalog", "twitterbot", "linkedinbot",
	"slackbot", "telegrambot", "discordbot",
	// generic crawler words
	"spider", "crawler", "scrapy",
	// command line / scripting tools
	"curl/", "wget", "python-requests", "python-urllib", "aiohttp",
	"go-http-client", "java/", "okhttp", "apache-httpclient", "libwww-perl",
	"node-fetch", "axios/", "insomnia", "httpie", "postmanruntime",
	// automation / headless browsers
	"headless", "phantomjs", "selenium", "puppeteer", "playwright",
}

// botFilterEnabled reports whether bot filtering is turned on.
// Default: enabled. Disabled with BOT_FILTER=0/false/off/no.
func botFilterEnabled() bool {
	setting := strings.ToLower(strings.TrimSpace(os.Getenv("BOT_FILTER")))
	switch setting {
	case "0", "false", "off", "no":
		return false
	}
	return true
}

// DetectBotUserAgent inspects a User-Agent string.
// It returns the matched bot keyword, or "" when the agent looks human.
// An empty User-Agent counts as a bot: real browsers always send one.
func DetectBotUserAgent(userAgent string) string {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	if ua == "" {
		return "empty-agent"
	}
	for _, keyword := range botKeywords {
		if strings.Contains(ua, keyword) {
			return keyword
		}
	}
	return ""
}
