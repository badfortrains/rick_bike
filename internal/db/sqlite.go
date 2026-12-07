package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/badfortrains/rick_bike/internal/models"
	_ "modernc.org/sqlite"
)

// Store wraps the SQLite database connection.
type Store struct {
	db *sql.DB
}

// Stats summarizes database contents.
type Stats struct {
	TotalListings    int
	EnrichedListings int
	PendingEnrich    int
	CompleteBikes    int
	BySource         map[string]int
}

// RecentRow is a joined summary of a listing and its enrichment (if any).
type RecentRow struct {
	ID         int64
	Source     string
	ExternalID string
	Title      string
	Price      *int
	Location   string
	URL        string
	PostedAt   *time.Time
	Brand      string
	Model      string
	BikeType   string
	FrameSize  string
	DealScore  *int
	Summary    string
}

// Open opens (or creates) the SQLite database at path and applies migrations.
func Open(path string) (*Store, error) {
	if path != ":memory:" {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db dir: %w", err)
			}
		}
	}

	dsn := path
	if path != ":memory:" {
		dsn = fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)", path)
	}

	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)

	if err := sqlDB.Ping(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	store := &Store{db: sqlDB}
	if err := store.migrate(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}
	return store, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS listings (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	source           TEXT NOT NULL,
	external_id      TEXT NOT NULL,
	url              TEXT NOT NULL,
	title            TEXT NOT NULL,
	price            INTEGER,
	price_text       TEXT NOT NULL DEFAULT '',
	location         TEXT NOT NULL DEFAULT '',
	latitude         REAL,
	longitude        REAL,
	description      TEXT NOT NULL DEFAULT '',
	posted_at        TEXT,
	updated_at       TEXT,
	attributes_json  TEXT NOT NULL DEFAULT '{}',
	image_urls_json  TEXT NOT NULL DEFAULT '[]',
	raw_json_ld      TEXT NOT NULL DEFAULT '',
	first_scraped_at TEXT NOT NULL,
	last_seen_at     TEXT NOT NULL,
	UNIQUE(source, external_id)
);

CREATE INDEX IF NOT EXISTS idx_listings_source_seen ON listings(source, last_seen_at DESC);
CREATE INDEX IF NOT EXISTS idx_listings_posted_at ON listings(posted_at DESC);

CREATE TABLE IF NOT EXISTS listing_enrichments (
	listing_id                 INTEGER PRIMARY KEY REFERENCES listings(id) ON DELETE CASCADE,
	model_used                 TEXT NOT NULL,
	enriched_at                TEXT NOT NULL,
	brand                      TEXT NOT NULL DEFAULT '',
	model                      TEXT NOT NULL DEFAULT '',
	year                       INTEGER,
	bike_type                  TEXT NOT NULL DEFAULT '',
	frame_size_raw             TEXT NOT NULL DEFAULT '',
	frame_size_cm              REAL,
	rider_height_min_inches    INTEGER,
	rider_height_max_inches    INTEGER,
	frame_material             TEXT NOT NULL DEFAULT '',
	wheel_size                 TEXT NOT NULL DEFAULT '',
	groupset                   TEXT NOT NULL DEFAULT '',
	brake_type                 TEXT NOT NULL DEFAULT '',
	is_electric                INTEGER NOT NULL DEFAULT 0,
	condition_assessment       TEXT NOT NULL DEFAULT '',
	is_complete_bike           INTEGER NOT NULL DEFAULT 1,
	estimated_retail_value_usd INTEGER,
	deal_score                 INTEGER,
	deal_notes                 TEXT NOT NULL DEFAULT '',
	summary                    TEXT NOT NULL DEFAULT '',
	red_flags_json             TEXT NOT NULL DEFAULT '[]',
	raw_json                   TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_enrichments_bike_type ON listing_enrichments(bike_type);
CREATE INDEX IF NOT EXISTS idx_enrichments_brand ON listing_enrichments(brand);
CREATE INDEX IF NOT EXISTS idx_enrichments_deal_score ON listing_enrichments(deal_score DESC);
`
	_, err := s.db.Exec(schema)
	return err
}

// HasListing reports whether a listing with (source, externalID) already exists.
func (s *Store) HasListing(ctx context.Context, source, externalID string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(
		ctx,
		`SELECT 1 FROM listings WHERE source = ? AND external_id = ? LIMIT 1`,
		source, externalID,
	).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// TouchListing updates last_seen_at for an already-indexed listing.
func (s *Store) TouchListing(ctx context.Context, source, externalID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(
		ctx,
		`UPDATE listings SET last_seen_at = ? WHERE source = ? AND external_id = ?`,
		now, source, externalID,
	)
	return err
}

// UpsertListing inserts a new listing or updates an existing one, returning its DB ID.
func (s *Store) UpsertListing(ctx context.Context, l *models.Listing) (int64, error) {
	now := time.Now().UTC()
	if l.FirstScrapedAt.IsZero() {
		l.FirstScrapedAt = now
	}
	if l.LastSeenAt.IsZero() {
		l.LastSeenAt = now
	}

	attrsJSON, err := json.Marshal(nonNilMap(l.Attributes))
	if err != nil {
		return 0, fmt.Errorf("marshal attributes: %w", err)
	}
	imgsJSON, err := json.Marshal(nonNilSlice(l.ImageURLs))
	if err != nil {
		return 0, fmt.Errorf("marshal image_urls: %w", err)
	}

	const q = `
INSERT INTO listings (
	source, external_id, url, title, price, price_text, location,
	latitude, longitude, description, posted_at, updated_at,
	attributes_json, image_urls_json, raw_json_ld, first_scraped_at, last_seen_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(source, external_id) DO UPDATE SET
	url             = excluded.url,
	title           = excluded.title,
	price           = excluded.price,
	price_text      = excluded.price_text,
	location        = excluded.location,
	latitude        = COALESCE(excluded.latitude, listings.latitude),
	longitude       = COALESCE(excluded.longitude, listings.longitude),
	description     = CASE WHEN excluded.description != '' THEN excluded.description ELSE listings.description END,
	posted_at       = COALESCE(excluded.posted_at, listings.posted_at),
	updated_at      = COALESCE(excluded.updated_at, listings.updated_at),
	attributes_json = CASE WHEN excluded.attributes_json != '{}' THEN excluded.attributes_json ELSE listings.attributes_json END,
	image_urls_json = CASE WHEN excluded.image_urls_json != '[]' THEN excluded.image_urls_json ELSE listings.image_urls_json END,
	raw_json_ld     = CASE WHEN excluded.raw_json_ld != '' THEN excluded.raw_json_ld ELSE listings.raw_json_ld END,
	last_seen_at    = excluded.last_seen_at
RETURNING id`

	var id int64
	err = s.db.QueryRowContext(
		ctx, q,
		l.Source,
		l.ExternalID,
		l.URL,
		l.Title,
		nullIntPtr(l.Price),
		l.PriceText,
		l.Location,
		nullFloatPtr(l.Latitude),
		nullFloatPtr(l.Longitude),
		l.Description,
		nullTimePtr(l.PostedAt),
		nullTimePtr(l.UpdatedAt),
		string(attrsJSON),
		string(imgsJSON),
		l.RawJSONLD,
		l.FirstScrapedAt.UTC().Format(time.RFC3339),
		l.LastSeenAt.UTC().Format(time.RFC3339),
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert listing %s/%s: %w", l.Source, l.ExternalID, err)
	}
	l.ID = id
	return id, nil
}

// ListPendingEnrichment returns listings that have not yet been enriched (or all
// listings if includeEnriched is true), ordered newest first.
func (s *Store) ListPendingEnrichment(ctx context.Context, limit int, includeEnriched bool) ([]models.Listing, error) {
	if limit <= 0 {
		limit = 50
	}

	var query string
	if includeEnriched {
		query = `
SELECT l.id, l.source, l.external_id, l.url, l.title, l.price, l.price_text,
       l.location, l.latitude, l.longitude, l.description, l.posted_at, l.updated_at,
       l.attributes_json, l.image_urls_json, l.raw_json_ld, l.first_scraped_at, l.last_seen_at
FROM listings l
ORDER BY l.first_scraped_at DESC
LIMIT ?`
	} else {
		query = `
SELECT l.id, l.source, l.external_id, l.url, l.title, l.price, l.price_text,
       l.location, l.latitude, l.longitude, l.description, l.posted_at, l.updated_at,
       l.attributes_json, l.image_urls_json, l.raw_json_ld, l.first_scraped_at, l.last_seen_at
FROM listings l
LEFT JOIN listing_enrichments e ON e.listing_id = l.id
WHERE e.listing_id IS NULL
ORDER BY l.first_scraped_at DESC
LIMIT ?`
	}

	rows, err := s.db.QueryContext(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("query pending enrichment: %w", err)
	}
	defer rows.Close()

	var out []models.Listing
	for rows.Next() {
		l, err := scanListing(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SaveEnrichment inserts or replaces the Gemini enrichment for a listing.
func (s *Store) SaveEnrichment(ctx context.Context, e *models.Enrichment) error {
	if e.EnrichedAt.IsZero() {
		e.EnrichedAt = time.Now().UTC()
	}

	redFlagsJSON, err := json.Marshal(nonNilSlice(e.RedFlags))
	if err != nil {
		return fmt.Errorf("marshal red_flags: %w", err)
	}

	const q = `
INSERT INTO listing_enrichments (
	listing_id, model_used, enriched_at, brand, model, year, bike_type,
	frame_size_raw, frame_size_cm, rider_height_min_inches, rider_height_max_inches,
	frame_material, wheel_size, groupset, brake_type, is_electric,
	condition_assessment, is_complete_bike, estimated_retail_value_usd,
	deal_score, deal_notes, summary, red_flags_json, raw_json
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(listing_id) DO UPDATE SET
	model_used                 = excluded.model_used,
	enriched_at                = excluded.enriched_at,
	brand                      = excluded.brand,
	model                      = excluded.model,
	year                       = excluded.year,
	bike_type                  = excluded.bike_type,
	frame_size_raw             = excluded.frame_size_raw,
	frame_size_cm              = excluded.frame_size_cm,
	rider_height_min_inches    = excluded.rider_height_min_inches,
	rider_height_max_inches    = excluded.rider_height_max_inches,
	frame_material             = excluded.frame_material,
	wheel_size                 = excluded.wheel_size,
	groupset                   = excluded.groupset,
	brake_type                 = excluded.brake_type,
	is_electric                = excluded.is_electric,
	condition_assessment       = excluded.condition_assessment,
	is_complete_bike           = excluded.is_complete_bike,
	estimated_retail_value_usd = excluded.estimated_retail_value_usd,
	deal_score                 = excluded.deal_score,
	deal_notes                 = excluded.deal_notes,
	summary                    = excluded.summary,
	red_flags_json             = excluded.red_flags_json,
	raw_json                   = excluded.raw_json`

	_, err = s.db.ExecContext(
		ctx, q,
		e.ListingID,
		e.ModelUsed,
		e.EnrichedAt.UTC().Format(time.RFC3339),
		e.Brand,
		e.Model,
		nullIntPtr(e.Year),
		e.BikeType,
		e.FrameSizeRaw,
		nullFloatPtr(e.FrameSizeCM),
		nullIntPtr(e.RiderHeightMinInches),
		nullIntPtr(e.RiderHeightMaxInches),
		e.FrameMaterial,
		e.WheelSize,
		e.Groupset,
		e.BrakeType,
		boolToInt(e.IsElectric),
		e.ConditionAssessment,
		boolToInt(e.IsCompleteBike),
		nullIntPtr(e.EstimatedRetailValueUSD),
		nullIntPtr(e.DealScore),
		e.DealNotes,
		e.Summary,
		string(redFlagsJSON),
		e.RawJSON,
	)
	if err != nil {
		return fmt.Errorf("save enrichment for listing %d: %w", e.ListingID, err)
	}
	return nil
}

// GetStats returns high-level counts across listings and enrichments.
func (s *Store) GetStats(ctx context.Context) (*Stats, error) {
	st := &Stats{BySource: make(map[string]int)}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM listings`).Scan(&st.TotalListings); err != nil {
		return nil, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM listing_enrichments`).Scan(&st.EnrichedListings); err != nil {
		return nil, err
	}
	st.PendingEnrich = st.TotalListings - st.EnrichedListings

	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM listing_enrichments WHERE is_complete_bike = 1`).Scan(&st.CompleteBikes); err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(ctx, `SELECT source, COUNT(*) FROM listings GROUP BY source`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var src string
		var cnt int
		if err := rows.Scan(&src, &cnt); err != nil {
			return nil, err
		}
		st.BySource[src] = cnt
	}
	return st, rows.Err()
}

// ListRecent returns the most recently scraped listings joined with enrichment fields.
func (s *Store) ListRecent(ctx context.Context, limit int) ([]RecentRow, error) {
	if limit <= 0 {
		limit = 20
	}
	const q = `
SELECT l.id, l.source, l.external_id, l.title, l.price, l.location, l.url, l.posted_at,
       COALESCE(e.brand, ''), COALESCE(e.model, ''), COALESCE(e.bike_type, ''),
       COALESCE(e.frame_size_raw, ''), e.deal_score, COALESCE(e.summary, '')
FROM listings l
LEFT JOIN listing_enrichments e ON e.listing_id = l.id
ORDER BY l.first_scraped_at DESC
LIMIT ?`

	rows, err := s.db.QueryContext(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []RecentRow
	for rows.Next() {
		var r RecentRow
		var price sql.NullInt64
		var posted sql.NullString
		var dealScore sql.NullInt64
		if err := rows.Scan(
			&r.ID, &r.Source, &r.ExternalID, &r.Title, &price, &r.Location, &r.URL, &posted,
			&r.Brand, &r.Model, &r.BikeType, &r.FrameSize, &dealScore, &r.Summary,
		); err != nil {
			return nil, err
		}
		if price.Valid {
			v := int(price.Int64)
			r.Price = &v
		}
		if posted.Valid {
			if t, err := time.Parse(time.RFC3339, posted.String); err == nil {
				r.PostedAt = &t
			}
		}
		if dealScore.Valid {
			v := int(dealScore.Int64)
			r.DealScore = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanListing(rows *sql.Rows) (models.Listing, error) {
	var l models.Listing
	var price sql.NullInt64
	var lat, lng sql.NullFloat64
	var posted, updated sql.NullString
	var attrsJSON, imgsJSON string
	var firstScraped, lastSeen string

	err := rows.Scan(
		&l.ID, &l.Source, &l.ExternalID, &l.URL, &l.Title, &price, &l.PriceText,
		&l.Location, &lat, &lng, &l.Description, &posted, &updated,
		&attrsJSON, &imgsJSON, &l.RawJSONLD, &firstScraped, &lastSeen,
	)
	if err != nil {
		return l, err
	}
	if price.Valid {
		v := int(price.Int64)
		l.Price = &v
	}
	if lat.Valid {
		v := lat.Float64
		l.Latitude = &v
	}
	if lng.Valid {
		v := lng.Float64
		l.Longitude = &v
	}
	if posted.Valid {
		if t, err := time.Parse(time.RFC3339, posted.String); err == nil {
			l.PostedAt = &t
		}
	}
	if updated.Valid {
		if t, err := time.Parse(time.RFC3339, updated.String); err == nil {
			l.UpdatedAt = &t
		}
	}
	if t, err := time.Parse(time.RFC3339, firstScraped); err == nil {
		l.FirstScrapedAt = t
	}
	if t, err := time.Parse(time.RFC3339, lastSeen); err == nil {
		l.LastSeenAt = t
	}
	if attrsJSON != "" {
		_ = json.Unmarshal([]byte(attrsJSON), &l.Attributes)
	}
	if imgsJSON != "" {
		_ = json.Unmarshal([]byte(imgsJSON), &l.ImageURLs)
	}
	return l, nil
}

func nullIntPtr(v *int) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*v), Valid: true}
}

func nullFloatPtr(v *float64) sql.NullFloat64 {
	if v == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *v, Valid: true}
}

func nullTimePtr(t *time.Time) sql.NullString {
	if t == nil || t.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: t.UTC().Format(time.RFC3339), Valid: true}
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

