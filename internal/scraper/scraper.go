package scraper

import (
	"context"

	"github.com/badfortrains/rick_bike/internal/models"
)

// ExistingChecker lets a scraper skip refetching full detail pages for listings
// already stored in SQLite while still touching their last_seen_at timestamp.
type ExistingChecker interface {
	HasListing(ctx context.Context, source, externalID string) (bool, error)
	TouchListing(ctx context.Context, source, externalID string) error
}

// ScrapeResult summarizes a scrape run.
type ScrapeResult struct {
	Listings      []models.Listing
	TotalFound    int
	SkippedKnown  int
	DetailErrors  int
}

// Scraper defines the interface for any bike listing source (Craigslist,
// Facebook Marketplace via Apify, etc.).
type Scraper interface {
	Name() string
	Scrape(ctx context.Context, checker ExistingChecker) (*ScrapeResult, error)
}

