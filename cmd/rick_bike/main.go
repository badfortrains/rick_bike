package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/badfortrains/rick_bike/internal/config"
	"github.com/badfortrains/rick_bike/internal/db"
	"github.com/badfortrains/rick_bike/internal/enricher"
	"github.com/badfortrains/rick_bike/internal/scraper"
)

func main() {
	// Load .env if present (silently ignored when running under cron with env vars).
	_ = godotenv.Load()

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "scrape":
		err = runScrapeCmd(ctx, args, logger)
	case "enrich":
		err = runEnrichCmd(ctx, args, logger)
	case "run":
		err = runAllCmd(ctx, args, logger)
	case "stats":
		err = runStatsCmd(ctx, args)
	case "help", "-h", "--help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", cmd)
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		logger.Error("command failed", "cmd", cmd, "err", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `rick_bike - Local East Bay bike listing indexer

Usage:
  rick_bike <command> [flags]

Commands:
  scrape   Scrape Craigslist East Bay bike listings into SQLite
  enrich   Enrich unenriched listings in SQLite using Gemini Flash
  run      Run scrape followed by enrich (recommended for cron)
  stats    Print database stats and recent listings

Environment variables (also loaded from .env if present):
  RICK_BIKE_DB            SQLite path (default: ./data/rick_bike.db)
  CRAIGSLIST_SEARCH_URLS  Comma-separated Craigslist search URLs
                          (default: https://www.craigslist.org/search/subarea/eby?cat=bia)
  SCRAPE_DELAY_MS         Delay between HTTP requests in ms (default: 1500)
  SCRAPE_MAX_NEW          Max new detail pages per run (default: 100)
  GEMINI_API_KEY          Gemini API key (Google AI Studio or Vertex AI Express Mode)
  GEMINI_BACKEND          API backend: gemini or vertex (default: gemini)
  GEMINI_MODEL            Gemini model name (default: gemini-3-flash-preview)
  GEMINI_THINKING_LEVEL   Thinking effort: low, medium, high, xhigh, default (default: low)
  GEMINI_MEDIA_RESOLUTION Image resolution: low, medium, high, default (default: medium)
  ENRICH_LIMIT            Max listings to enrich per run (default: 50)
  ENRICH_MAX_IMAGES       Max listing photos sent to Gemini per listing (default: 4; 0 = text only)
`)
}

func runScrapeCmd(ctx context.Context, args []string, logger *slog.Logger) error {
	cfg := config.LoadFromEnv()
	fs := flag.NewFlagSet("scrape", flag.ExitOnError)
	var urlsCSV string
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&urlsCSV, "urls", strings.Join(cfg.SearchURLs, ","), "Comma-separated Craigslist search URLs")
	fs.IntVar(&cfg.MaxNewListings, "max-new", cfg.MaxNewListings, "Max new listing detail pages to fetch (0 = unlimited)")
	fs.DurationVar(&cfg.RequestDelay, "delay", cfg.RequestDelay, "Delay between HTTP requests")
	fs.BoolVar(&cfg.ForceRefetch, "force-refetch", false, "Refetch detail pages even for already-known listings")
	_ = fs.Parse(args)
	cfg.SearchURLs = splitNonEmpty(urlsCSV)

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()

	return doScrape(ctx, cfg, store, logger)
}

func runEnrichCmd(ctx context.Context, args []string, logger *slog.Logger) error {
	cfg := config.LoadFromEnv()
	fs := flag.NewFlagSet("enrich", flag.ExitOnError)
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.GeminiModel, "model", cfg.GeminiModel, "Gemini model name")
	fs.StringVar(&cfg.GeminiThinkingLevel, "thinking-level", cfg.GeminiThinkingLevel, "Thinking level (low, medium, high, xhigh, default)")
	fs.StringVar(&cfg.GeminiMediaResolution, "media-resolution", cfg.GeminiMediaResolution, "Image media resolution (low, medium, high, default)")
	fs.IntVar(&cfg.EnrichLimit, "limit", cfg.EnrichLimit, "Max listings to enrich")
	fs.IntVar(&cfg.EnrichMaxImages, "max-images", cfg.EnrichMaxImages, "Max listing photos to send to Gemini (0 = text only)")
	fs.DurationVar(&cfg.EnrichDelay, "delay", cfg.EnrichDelay, "Delay between Gemini API requests")
	fs.BoolVar(&cfg.ReEnrich, "re-enrich", false, "Re-enrich listings that already have enrichments")
	_ = fs.Parse(args)

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()

	return doEnrich(ctx, cfg, store, logger)
}

func runAllCmd(ctx context.Context, args []string, logger *slog.Logger) error {
	cfg := config.LoadFromEnv()
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var urlsCSV string
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&urlsCSV, "urls", strings.Join(cfg.SearchURLs, ","), "Comma-separated Craigslist search URLs")
	fs.IntVar(&cfg.MaxNewListings, "max-new", cfg.MaxNewListings, "Max new listing detail pages to fetch")
	fs.DurationVar(&cfg.RequestDelay, "scrape-delay", cfg.RequestDelay, "Delay between scrape HTTP requests")
	fs.StringVar(&cfg.GeminiModel, "model", cfg.GeminiModel, "Gemini model name")
	fs.StringVar(&cfg.GeminiThinkingLevel, "thinking-level", cfg.GeminiThinkingLevel, "Thinking level (low, medium, high, xhigh, default)")
	fs.StringVar(&cfg.GeminiMediaResolution, "media-resolution", cfg.GeminiMediaResolution, "Image media resolution (low, medium, high, default)")
	fs.IntVar(&cfg.EnrichLimit, "enrich-limit", cfg.EnrichLimit, "Max listings to enrich")
	fs.IntVar(&cfg.EnrichMaxImages, "max-images", cfg.EnrichMaxImages, "Max listing photos to send to Gemini (0 = text only)")
	fs.DurationVar(&cfg.EnrichDelay, "enrich-delay", cfg.EnrichDelay, "Delay between Gemini API requests")
	_ = fs.Parse(args)
	cfg.SearchURLs = splitNonEmpty(urlsCSV)

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()

	if err := doScrape(ctx, cfg, store, logger); err != nil {
		return fmt.Errorf("scrape step: %w", err)
	}
	if err := doEnrich(ctx, cfg, store, logger); err != nil {
		return fmt.Errorf("enrich step: %w", err)
	}
	return nil
}

func runStatsCmd(ctx context.Context, args []string) error {
	cfg := config.LoadFromEnv()
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	var recent int
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.IntVar(&recent, "recent", 10, "Number of recent listings to display")
	_ = fs.Parse(args)

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()

	st, err := store.GetStats(ctx)
	if err != nil {
		return err
	}

	fmt.Printf("Database:          %s\n", cfg.DBPath)
	fmt.Printf("Total listings:    %d\n", st.TotalListings)
	fmt.Printf("Enriched listings: %d\n", st.EnrichedListings)
	fmt.Printf("Pending enrich:    %d\n", st.PendingEnrich)
	fmt.Printf("Complete bikes:    %d\n", st.CompleteBikes)
	for src, cnt := range st.BySource {
		fmt.Printf("  source=%-20s %d\n", src, cnt)
	}

	if len(st.UsageByModel) > 0 {
		fmt.Printf("\nLLM usage & estimated cost:\n")
		for _, u := range st.UsageByModel {
			fmt.Printf("  %-24s %d enriched (%d with usage) | imgs=%d | in=%d (cached=%d) | thoughts=%d | out=%d | est=$%.4f\n",
				u.Model, u.Listings, u.TrackedListings, u.ImagesSent,
				u.PromptTokens, u.CachedTokens, u.ThoughtsTokens, u.OutputTokens, u.EstimatedCostUSD)
		}
		fmt.Printf("  %-24s in=%d (cached=%d) | thoughts=%d | out=%d | est=$%.4f\n",
			"TOTAL (tracked)", st.TotalPromptTokens, st.TotalCachedTokens,
			st.TotalThoughtsTokens, st.TotalOutputTokens, st.TotalEstimatedCostUSD)
	}

	if recent > 0 {
		rows, err := store.ListRecent(ctx, recent)
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			fmt.Printf("\nMost recent %d listings:\n", len(rows))
			for _, r := range rows {
				priceStr := "N/A"
				if r.Price != nil {
					priceStr = fmt.Sprintf("$%d", *r.Price)
				}
				meta := ""
				if r.Brand != "" || r.BikeType != "" {
					meta = fmt.Sprintf(" [%s %s | %s | %s]", r.Brand, r.Model, r.BikeType, r.FrameSize)
				}
				score := ""
				if r.DealScore != nil {
					score = fmt.Sprintf(" (deal %d/10)", *r.DealScore)
				}
				fmt.Printf("- #%d %s | %s (%s)%s%s\n  %s\n",
					r.ID, priceStr, r.Title, r.Location, meta, score, r.URL)
			}
		}
	}
	return nil
}

func doScrape(ctx context.Context, cfg config.Config, store *db.Store, logger *slog.Logger) error {
	cl := scraper.NewCraigslistScraper(scraper.CraigslistOptions{
		SearchURLs:     cfg.SearchURLs,
		RequestDelay:   cfg.RequestDelay,
		MaxNewListings: cfg.MaxNewListings,
		ForceRefetch:   cfg.ForceRefetch,
		UserAgent:      cfg.UserAgent,
		Logger:         logger,
	})

	res, err := cl.Scrape(ctx, store)
	if err != nil {
		return err
	}

	saved := 0
	for i := range res.Listings {
		if _, err := store.UpsertListing(ctx, &res.Listings[i]); err != nil {
			logger.Warn("upsert listing failed", "external_id", res.Listings[i].ExternalID, "err", err)
			continue
		}
		saved++
	}

	logger.Info("scrape complete",
		"source", cl.Name(),
		"total_found", res.TotalFound,
		"skipped_known", res.SkippedKnown,
		"saved", saved,
		"detail_errors", res.DetailErrors,
	)
	return nil
}

func doEnrich(ctx context.Context, cfg config.Config, store *db.Store, logger *slog.Logger) error {
	gem, err := enricher.NewGeminiEnricher(ctx, enricher.GeminiOptions{
		APIKey:          cfg.GeminiAPIKey,
		Backend:         cfg.GeminiBackend,
		Model:           cfg.GeminiModel,
		ThinkingLevel:   cfg.GeminiThinkingLevel,
		MediaResolution: cfg.GeminiMediaResolution,
		MaxImages:       cfg.EnrichMaxImages,
		UserAgent:       cfg.UserAgent,
		Logger:          logger,
	})
	if err != nil {
		return err
	}

	listings, err := store.ListPendingEnrichment(ctx, cfg.EnrichLimit, cfg.ReEnrich)
	if err != nil {
		return err
	}
	if len(listings) == 0 {
		logger.Info("no listings pending enrichment")
		return nil
	}

	logger.Info("starting enrichment", "count", len(listings), "model", cfg.GeminiModel, "max_images", cfg.EnrichMaxImages)
	enrichedCount := 0
	errCount := 0
	var runPromptTokens, runThoughtsTokens, runOutputTokens int
	var runCostUSD float64

	for i, l := range listings {
		if i > 0 && cfg.EnrichDelay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(cfg.EnrichDelay):
			}
		}

		e, err := gem.Enrich(ctx, l)
		if err != nil {
			logger.Warn("enrich listing failed", "id", l.ID, "title", l.Title, "err", err)
			errCount++
			continue
		}
		if err := store.SaveEnrichment(ctx, e); err != nil {
			logger.Warn("save enrichment failed", "id", l.ID, "err", err)
			errCount++
			continue
		}
		enrichedCount++
		runPromptTokens += e.PromptTokens
		runThoughtsTokens += e.ThoughtsTokens
		runOutputTokens += e.OutputTokens
		runCostUSD += e.EstimatedCostUSD
		logger.Info("enriched listing",
			"id", l.ID,
			"brand", e.Brand,
			"model", e.Model,
			"type", e.BikeType,
			"complete_bike", e.IsCompleteBike,
			"images", e.ImagesSent,
			"in_tok", e.PromptTokens,
			"think_tok", e.ThoughtsTokens,
			"out_tok", e.OutputTokens,
			"est_usd", fmt.Sprintf("$%.5f", e.EstimatedCostUSD),
		)
	}

	logger.Info("enrichment complete",
		"enriched", enrichedCount,
		"errors", errCount,
		"in_tok", runPromptTokens,
		"think_tok", runThoughtsTokens,
		"out_tok", runOutputTokens,
		"est_usd", fmt.Sprintf("$%.4f", runCostUSD),
	)
	return nil
}

func splitNonEmpty(csv string) []string {
	parts := strings.Split(csv, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}
