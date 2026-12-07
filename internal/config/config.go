package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultDBPath                = "./data/rick_bike.db"
	DefaultSearchURL             = "https://www.craigslist.org/search/subarea/eby?cat=bia"
	DefaultGeminiModel           = "gemini-3-flash-preview"
	DefaultGeminiThinkingLevel   = "low"
	DefaultGeminiMediaResolution = "medium"
	DefaultRequestDelay          = 1500 * time.Millisecond
	DefaultMaxListings           = 100
	DefaultEnrichLimit           = 50
	DefaultEnrichMaxImages       = 4
)

// Config holds runtime settings loaded from environment variables and CLI flags.
type Config struct {
	DBPath                string
	SearchURLs            []string
	RequestDelay          time.Duration
	MaxNewListings        int
	ForceRefetch          bool
	UserAgent             string
	GeminiAPIKey          string
	GeminiBackend         string
	GeminiModel           string
	GeminiThinkingLevel   string
	GeminiMediaResolution string
	EnrichLimit           int
	EnrichDelay           time.Duration
	EnrichMaxImages       int
	ReEnrich              bool
}

// LoadFromEnv populates a Config with defaults overridden by environment variables.
func LoadFromEnv() Config {
	cfg := Config{
		DBPath:         envOrDefault("RICK_BIKE_DB", DefaultDBPath),
		SearchURLs:     splitCSV(envOrDefault("CRAIGSLIST_SEARCH_URLS", DefaultSearchURL)),
		RequestDelay:   envDurationMS("SCRAPE_DELAY_MS", DefaultRequestDelay),
		MaxNewListings: envInt("SCRAPE_MAX_NEW", DefaultMaxListings),
		UserAgent: envOrDefault(
			"SCRAPE_USER_AGENT",
			"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		),
		GeminiAPIKey:          os.Getenv("GEMINI_API_KEY"),
		GeminiBackend:         envOrDefault("GEMINI_BACKEND", "gemini"),
		GeminiModel:           envOrDefault("GEMINI_MODEL", DefaultGeminiModel),
		GeminiThinkingLevel:   envOrDefault("GEMINI_THINKING_LEVEL", DefaultGeminiThinkingLevel),
		GeminiMediaResolution: envOrDefault("GEMINI_MEDIA_RESOLUTION", DefaultGeminiMediaResolution),
		EnrichLimit:           envInt("ENRICH_LIMIT", DefaultEnrichLimit),
		EnrichDelay:           envDurationMS("ENRICH_DELAY_MS", 500*time.Millisecond),
		EnrichMaxImages:       envInt("ENRICH_MAX_IMAGES", DefaultEnrichMaxImages),
	}
	return cfg
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func envDurationMS(key string, fallback time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if ms, err := strconv.Atoi(v); err == nil && ms >= 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return fallback
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
