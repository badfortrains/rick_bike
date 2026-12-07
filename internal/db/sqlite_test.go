package db

import (
	"context"
	"testing"
	"time"

	"github.com/badfortrains/rick_bike/internal/models"
)

func TestStoreLifecycle(t *testing.T) {
	ctx := context.Background()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) failed: %v", err)
	}
	defer store.Close()

	price := 850
	lat, lng := 37.8715, -122.2730
	posted := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)

	listing := &models.Listing{
		Source:      models.SourceCraigslist,
		ExternalID:  "7800123456",
		URL:         "https://sfbay.craigslist.org/eby/bik/d/berkeley-surly-cross-check/7800123456.html",
		Title:       "Surly Cross-Check 56cm",
		Price:       &price,
		PriceText:   "$850",
		Location:    "berkeley",
		Latitude:    &lat,
		Longitude:   &lng,
		Description: "Great steel commuter/gravel bike with Shimano 105.",
		PostedAt:    &posted,
		Attributes: map[string]string{
			"bicycle frame material": "steel",
			"frame size":             "56cm",
		},
		ImageURLs: []string{"https://images.craigslist.org/img1.jpg"},
	}

	id, err := store.UpsertListing(ctx, listing)
	if err != nil {
		t.Fatalf("UpsertListing failed: %v", err)
	}
	if id <= 0 {
		t.Fatalf("expected positive id, got %d", id)
	}

	exists, err := store.HasListing(ctx, models.SourceCraigslist, "7800123456")
	if err != nil || !exists {
		t.Fatalf("expected HasListing=true, got %v, err=%v", exists, err)
	}

	pending, err := store.ListPendingEnrichment(ctx, 10, false)
	if err != nil {
		t.Fatalf("ListPendingEnrichment failed: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending listing, got %d", len(pending))
	}
	if pending[0].Attributes["frame size"] != "56cm" {
		t.Fatalf("expected preserved attributes, got %+v", pending[0].Attributes)
	}

	year := 2019
	cm := 56.0
	tireMM := 38.0
	score := 8
	retail := 1500
	enr := &models.Enrichment{
		ListingID:               id,
		ModelUsed:               "gemini-2.5-flash",
		Brand:                   "Surly",
		Model:                   "Cross-Check",
		Year:                    &year,
		BikeType:                "gravel",
		FrameSizeRaw:            "56cm",
		FrameSizeCM:             &cm,
		FrameMaterial:           "steel",
		SuspensionType:          "rigid",
		WheelSize:               "700c",
		TireWidthRaw:            "38mm",
		TireWidthMM:             &tireMM,
		TireType:                "gravel",
		Groupset:                "Shimano 105",
		BrakeType:               "rim",
		IsElectric:              false,
		ConditionAssessment:     "good",
		IsCompleteBike:          true,
		EstimatedRetailValueUSD: &retail,
		DealScore:               &score,
		DealNotes:               "Fair price for a clean Cross-Check in the East Bay.",
		Summary:                 "56cm steel Surly Cross-Check with Shimano 105.",
		RedFlags:                []string{},
		RawJSON:                 `{"brand":"Surly"}`,
		ImagesSent:              3,
		PromptTokens:            1500,
		CachedTokens:            200,
		ThoughtsTokens:          300,
		OutputTokens:            250,
		EstimatedCostUSD:        0.0061,
	}

	if err := store.SaveEnrichment(ctx, enr); err != nil {
		t.Fatalf("SaveEnrichment failed: %v", err)
	}

	pendingAfter, err := store.ListPendingEnrichment(ctx, 10, false)
	if err != nil {
		t.Fatalf("ListPendingEnrichment after save failed: %v", err)
	}
	if len(pendingAfter) != 0 {
		t.Fatalf("expected 0 pending listings, got %d", len(pendingAfter))
	}

	stats, err := store.GetStats(ctx)
	if err != nil {
		t.Fatalf("GetStats failed: %v", err)
	}
	if stats.TotalListings != 1 || stats.EnrichedListings != 1 || stats.CompleteBikes != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if stats.TotalPromptTokens != 1500 || stats.TotalCachedTokens != 200 || stats.TotalThoughtsTokens != 300 || stats.TotalOutputTokens != 250 {
		t.Fatalf("unexpected token stats: %+v", stats)
	}
	if len(stats.UsageByModel) != 1 || stats.UsageByModel[0].ImagesSent != 3 || stats.UsageByModel[0].TrackedListings != 1 {
		t.Fatalf("unexpected usage by model: %+v", stats.UsageByModel)
	}

	recent, err := store.ListRecent(ctx, 5)
	if err != nil {
		t.Fatalf("ListRecent failed: %v", err)
	}
	if len(recent) != 1 || recent[0].Brand != "Surly" || recent[0].DealScore == nil || *recent[0].DealScore != 8 {
		t.Fatalf("unexpected recent rows: %+v", recent)
	}
}

