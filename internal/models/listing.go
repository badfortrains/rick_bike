package models

import "time"

// Source identifies where a bike listing was scraped from.
const (
	SourceCraigslist          = "craigslist"
	SourceFacebookMarketplace = "facebook_marketplace"
)

// Listing represents the raw, source-agnostic bike listing saved to SQLite.
type Listing struct {
	ID            int64
	Source        string
	ExternalID    string
	URL           string
	Title         string
	Price         *int
	PriceText     string
	Location      string
	Latitude      *float64
	Longitude     *float64
	Description   string
	PostedAt      *time.Time
	UpdatedAt     *time.Time
	Attributes    map[string]string
	ImageURLs     []string
	RawJSONLD     string
	FirstScrapedAt time.Time
	LastSeenAt    time.Time
}

// Enrichment holds structured bike metadata inferred by Gemini Flash.
type Enrichment struct {
	ListingID               int64     `json:"-"`
	ModelUsed               string    `json:"-"`
	EnrichedAt              time.Time `json:"-"`
	Brand                   string    `json:"brand"`
	Model                   string    `json:"model"`
	Year                    *int      `json:"year,omitempty"`
	BikeType                string    `json:"bike_type"`
	FrameSizeRaw            string    `json:"frame_size_raw"`
	FrameSizeCM             *float64  `json:"frame_size_cm,omitempty"`
	RiderHeightMinInches    *int      `json:"rider_height_min_inches,omitempty"`
	RiderHeightMaxInches    *int      `json:"rider_height_max_inches,omitempty"`
	FrameMaterial           string    `json:"frame_material"`
	SuspensionType          string    `json:"suspension_type"`
	WheelSize               string    `json:"wheel_size"`
	TireWidthRaw            string    `json:"tire_width_raw"`
	TireWidthMM             *float64  `json:"tire_width_mm,omitempty"`
	TireType                string    `json:"tire_type"`
	Groupset                string    `json:"groupset"`
	BrakeType               string    `json:"brake_type"`
	IsElectric              bool      `json:"is_electric"`
	ConditionAssessment     string    `json:"condition_assessment"`
	IsCompleteBike          bool      `json:"is_complete_bike"`
	EstimatedRetailValueUSD *int      `json:"estimated_retail_value_usd,omitempty"`
	DealScore               *int      `json:"deal_score,omitempty"`
	DealNotes               string    `json:"deal_notes"`
	Summary                 string    `json:"summary"`
	RedFlags                []string  `json:"red_flags"`
	RawJSON                 string    `json:"-"`
	ImagesSent              int       `json:"-"`
	PromptTokens            int       `json:"-"`
	CachedTokens            int       `json:"-"`
	ThoughtsTokens          int       `json:"-"`
	OutputTokens            int       `json:"-"`
	EstimatedCostUSD        float64   `json:"-"`
}

