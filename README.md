# rick_bike

Local indexer for East Bay Area bicycle listings (starting with Craigslist East Bay, designed to plug in Facebook Marketplace via Apify later).

## Architecture

- **`internal/scraper`**: `Scraper` interface + `CraigslistScraper` (parses `ol.cl-static-search-results` and individual listing detail pages, skipping already-indexed listings while updating `last_seen_at`).
- **`internal/db`**: Pure-Go SQLite (`modernc.org/sqlite`) with two tables:
  - `listings`: raw scraped fields, keyed by `(source, external_id)`.
  - `listing_enrichments`: 1:1 structured bike specs & buyer insights produced by Gemini Flash.
- **`internal/enricher`**: `GeminiEnricher` using `google.golang.org/genai` with multimodal image inputs (up to `ENRICH_MAX_IMAGES` photos per listing), configurable `GEMINI_THINKING_LEVEL` (default `low`), and JSON Schema structured outputs (supports both Google AI Studio via `GEMINI_BACKEND=gemini` and Vertex AI Express Mode via `GEMINI_BACKEND=vertex`).
- **`cmd/rick_bike`**: CLI with `scrape`, `enrich`, `run`, and `stats` subcommands.

## Setup

```bash
cp .env.example .env
# Edit .env and add your GEMINI_API_KEY

make build
make test
```

## Usage

```bash
# Scrape Craigslist East Bay bikes into ./data/rick_bike.db
./bin/rick_bike scrape

# Enrich unenriched listings with Gemini Flash
./bin/rick_bike enrich

# Run both scrape + enrich (recommended for cron)
./bin/rick_bike run

# Inspect DB counts and recent listings
./bin/rick_bike stats
```

Useful flags:
- `./bin/rick_bike scrape -max-new 25 -delay 2s`
- `./bin/rick_bike scrape -urls "https://www.craigslist.org/search/subarea/eby?cat=bia,https://www.craigslist.org/search/subarea/sfc?cat=bia"`
- `./bin/rick_bike enrich -limit 20 -max-images 4 -model gemini-3-flash-preview`

## Running as a Local Cron Job (macOS)

Build the binary once (`make build`), then add an entry with `crontab -e` to run every 30 minutes:

```cron
*/30 * * * * cd /Users/suzanna/Documents/code/rick_bike && ./bin/rick_bike run >> ./logs/cron.log 2>&1
```

(Make sure `mkdir -p /Users/suzanna/Documents/code/rick_bike/logs` exists and `.env` is configured.)

## Querying SQLite Directly

```bash
sqlite3 data/rick_bike.db "
SELECT l.price, e.brand, e.model, e.bike_type, e.frame_size_raw, e.deal_score, l.location, l.url
FROM listings l
JOIN listing_enrichments e ON e.listing_id = l.id
WHERE e.is_complete_bike = 1
ORDER BY e.deal_score DESC, l.posted_at DESC
LIMIT 20;
"
```

## Adding Facebook Marketplace (Future)

Implement `scraper.Scraper` in `internal/scraper/facebook_apify.go` using `models.SourceFacebookMarketplace`, and register it alongside `CraigslistScraper` in `cmd/rick_bike/main.go`. The SQLite schema and Gemini enrichment pipeline are already source-agnostic.
