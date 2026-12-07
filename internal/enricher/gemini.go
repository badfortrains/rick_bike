package enricher

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/badfortrains/rick_bike/internal/models"
	"google.golang.org/genai"
)

const maxImageBytes = 5 << 20 // 5 MiB safety cap per image

// Enricher extracts structured bike details from a raw listing.
type Enricher interface {
	Enrich(ctx context.Context, listing models.Listing) (*models.Enrichment, error)
}

// GeminiOptions configures GeminiEnricher.
type GeminiOptions struct {
	APIKey          string
	Backend         string // "gemini" (default, AI Studio) or "vertex" (Vertex AI)
	Model           string
	ThinkingLevel   string // "low", "medium", "high", "xhigh", "minimal", or ""/default
	MediaResolution string // "low", "medium", "high", or ""/default
	MaxImages       int
	UserAgent       string
	HTTPClient      *http.Client
	Logger          *slog.Logger
}

// GeminiEnricher uses Gemini Flash with structured JSON output (and optional
// listing images) to fill in normalized bike specifications and buyer insights.
type GeminiEnricher struct {
	client          *genai.Client
	model           string
	thinkingLevel   genai.ThinkingLevel
	mediaResolution genai.MediaResolution
	maxImages       int
	userAgent       string
	httpClient      *http.Client
	log             *slog.Logger
}

// NewGeminiEnricher initializes a Gemini API client with the provided options.
func NewGeminiEnricher(ctx context.Context, opts GeminiOptions) (*GeminiEnricher, error) {
	if strings.TrimSpace(opts.APIKey) == "" {
		return nil, fmt.Errorf("GEMINI_API_KEY is required for enrichment")
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = "gemini-3-flash-preview"
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ua := opts.UserAgent
	if ua == "" {
		ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}

	backend := resolveBackend(opts.Backend)
	clientCfg := &genai.ClientConfig{
		APIKey:  opts.APIKey,
		Backend: backend,
	}

	client, err := genai.NewClient(ctx, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("create genai client: %w", err)
	}

	thinkingLevel, err := parseThinkingLevel(opts.ThinkingLevel)
	if err != nil {
		return nil, err
	}
	mediaResolution, err := parseMediaResolution(opts.MediaResolution)
	if err != nil {
		return nil, err
	}

	logger.Info("initialized gemini client",
		"backend", backend.String(),
		"model", model,
		"thinking_level", string(thinkingLevel),
		"media_resolution", string(mediaResolution),
	)

	return &GeminiEnricher{
		client:          client,
		model:           model,
		thinkingLevel:   thinkingLevel,
		mediaResolution: mediaResolution,
		maxImages:       opts.MaxImages,
		userAgent:       ua,
		httpClient:      httpClient,
		log:             logger,
	}, nil
}

func parseMediaResolution(raw string) (genai.MediaResolution, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default":
		return "", nil
	case "low":
		return genai.MediaResolutionLow, nil
	case "medium":
		return genai.MediaResolutionMedium, nil
	case "high":
		return genai.MediaResolutionHigh, nil
	default:
		return "", fmt.Errorf("invalid GEMINI_MEDIA_RESOLUTION %q (expected low, medium, high, or default)", raw)
	}
}

func parseThinkingLevel(raw string) (genai.ThinkingLevel, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "default", "none":
		return "", nil
	case "minimal":
		return genai.ThinkingLevelMinimal, nil
	case "low":
		return genai.ThinkingLevelLow, nil
	case "medium":
		return genai.ThinkingLevelMedium, nil
	case "high":
		return genai.ThinkingLevelHigh, nil
	case "xhigh":
		return genai.ThinkingLevelXhigh, nil
	default:
		return "", fmt.Errorf("invalid GEMINI_THINKING_LEVEL %q (expected low, medium, high, xhigh, minimal, or default)", raw)
	}
}

func resolveBackend(configured string) genai.Backend {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "vertex", "vertexai":
		return genai.BackendVertexAI
	default:
		return genai.BackendGeminiAPI
	}
}

// Enrich downloads up to MaxImages listing photos, sends them along with the
// listing text to Gemini Flash, and parses the structured JSON response.
func (g *GeminiEnricher) Enrich(ctx context.Context, listing models.Listing) (*models.Enrichment, error) {
	imageParts := g.fetchImageParts(ctx, listing.ImageURLs)
	prompt := BuildPrompt(listing, len(imageParts))

	parts := make([]*genai.Part, 0, 1+len(imageParts))
	parts = append(parts, genai.NewPartFromText(prompt))
	parts = append(parts, imageParts...)

	contents := []*genai.Content{
		genai.NewContentFromParts(parts, genai.RoleUser),
	}

	temp := float32(0.1)
	genCfg := &genai.GenerateContentConfig{
		Temperature:      &temp,
		ResponseMIMEType: "application/json",
		ResponseSchema:   enrichmentSchema(),
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{
				{
					Text: "You are an expert bicycle mechanic and used-bike appraiser in the San Francisco Bay Area. " +
						"Extract accurate, structured bicycle metadata from classified listings and their attached photos. " +
						"Use the photos to verify or infer details the seller omitted (brand/model decals, brake type, rigid vs. suspension fork/frame, " +
						"drivetrain, tire tread/width, frame material/geometry cues, visible wear/rust, or stock-photo red flags). " +
						"Never hallucinate specs that are neither stated nor visible; use empty strings or omit numeric fields when unknown.",
				},
			},
		},
	}
	if g.thinkingLevel != "" {
		genCfg.ThinkingConfig = &genai.ThinkingConfig{
			ThinkingLevel: g.thinkingLevel,
		}
	}
	if g.mediaResolution != "" {
		genCfg.MediaResolution = g.mediaResolution
	}

	resp, err := g.client.Models.GenerateContent(
		ctx,
		g.model,
		contents,
		genCfg,
	)
	if err != nil {
		return nil, fmt.Errorf("gemini generate content: %w", err)
	}

	rawJSON := strings.TrimSpace(resp.Text())
	if rawJSON == "" {
		return nil, fmt.Errorf("gemini returned empty response")
	}

	e, err := ParseEnrichmentJSON(rawJSON, listing.ID, g.model)
	if err != nil {
		return nil, err
	}
	e.ImagesSent = len(imageParts)
	if u := resp.UsageMetadata; u != nil {
		e.PromptTokens = int(u.PromptTokenCount)
		e.CachedTokens = int(u.CachedContentTokenCount)
		e.ThoughtsTokens = int(u.ThoughtsTokenCount)
		e.OutputTokens = int(u.CandidatesTokenCount)
		e.EstimatedCostUSD = EstimateCostUSD(g.model, e.PromptTokens, e.CachedTokens, e.ThoughtsTokens, e.OutputTokens)
	}

	g.log.Debug("gemini enriched listing",
		"listing_id", listing.ID,
		"images_sent", e.ImagesSent,
		"prompt_tokens", e.PromptTokens,
		"thoughts_tokens", e.ThoughtsTokens,
		"output_tokens", e.OutputTokens,
		"est_cost_usd", fmt.Sprintf("%.5f", e.EstimatedCostUSD),
	)
	return e, nil
}

// EstimateCostUSD calculates an approximate USD cost from token counts using
// published per-1M-token rates for common Gemini models.
func EstimateCostUSD(model string, promptTokens, cachedTokens, thoughtsTokens, outputTokens int) float64 {
	var inPerM, cachedPerM, outPerM float64
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(m, "gemini-4-hydrogen"):
		inPerM, cachedPerM, outPerM = 1.50, 0.075, 7.50
	case strings.Contains(m, "gemini-4-neon"):
		inPerM, cachedPerM, outPerM = 2.50, 0.125, 12.50
	case strings.Contains(m, "gemini-3") && strings.Contains(m, "flash"):
		inPerM, cachedPerM, outPerM = 0.50, 0.05, 3.00
	case strings.Contains(m, "gemini-2.5-flash"):
		inPerM, cachedPerM, outPerM = 0.30, 0.03, 2.50
	default:
		return 0
	}

	uncachedPrompt := promptTokens - cachedTokens
	if uncachedPrompt < 0 {
		uncachedPrompt = 0
	}
	totalOut := outputTokens + thoughtsTokens
	return (float64(uncachedPrompt)*inPerM +
		float64(cachedTokens)*cachedPerM +
		float64(totalOut)*outPerM) / 1_000_000.0
}

func (g *GeminiEnricher) fetchImageParts(ctx context.Context, urls []string) []*genai.Part {
	if g.maxImages <= 0 || len(urls) == 0 {
		return nil
	}

	var parts []*genai.Part
	for _, u := range urls {
		if len(parts) >= g.maxImages {
			break
		}
		if strings.Contains(u, "_50x50") {
			continue
		}
		data, mimeType, err := g.downloadImage(ctx, u)
		if err != nil {
			g.log.Warn("skipping listing image", "url", u, "err", err)
			continue
		}
		parts = append(parts, genai.NewPartFromBytes(data, mimeType))
	}
	return parts
}

func (g *GeminiEnricher) downloadImage(ctx context.Context, imgURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", g.userAgent)
	req.Header.Set("Accept", "image/*")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("status %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("empty image body")
	}
	if len(data) > maxImageBytes {
		return nil, "", fmt.Errorf("image exceeds %d bytes", maxImageBytes)
	}

	mimeType := ""
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		if parsed, _, err := mime.ParseMediaType(ct); err == nil {
			mimeType = parsed
		}
	}
	if !strings.HasPrefix(mimeType, "image/") {
		mimeType = http.DetectContentType(data)
	}
	if !strings.HasPrefix(mimeType, "image/") {
		return nil, "", fmt.Errorf("unsupported content type %q", mimeType)
	}

	return data, mimeType, nil
}

// BuildPrompt formats a listing into a concise, deterministic prompt for Gemini.
func BuildPrompt(l models.Listing, attachedImages int) string {
	var b strings.Builder
	b.WriteString("Analyze this local used-bicycle listing")
	if attachedImages > 0 {
		fmt.Fprintf(&b, " and the %d attached photo(s)", attachedImages)
	}
	b.WriteString(" to extract structured details.\n\n")
	fmt.Fprintf(&b, "Source: %s\n", l.Source)
	fmt.Fprintf(&b, "Title: %s\n", l.Title)
	if l.Price != nil {
		fmt.Fprintf(&b, "Price: $%d (%s)\n", *l.Price, l.PriceText)
	} else if l.PriceText != "" {
		fmt.Fprintf(&b, "Price: %s\n", l.PriceText)
	}
	if l.Location != "" {
		fmt.Fprintf(&b, "Location: %s\n", l.Location)
	}
	fmt.Fprintf(&b, "Total listing photos: %d (attached to this request: %d)\n", len(l.ImageURLs), attachedImages)

	if len(l.Attributes) > 0 {
		b.WriteString("Listing Attributes:\n")
		keys := make([]string, 0, len(l.Attributes))
		for k := range l.Attributes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "- %s: %s\n", k, l.Attributes[k])
		}
	}

	b.WriteString("\nDescription:\n")
	if strings.TrimSpace(l.Description) != "" {
		b.WriteString(l.Description)
	} else {
		b.WriteString("(no description provided)")
	}
	b.WriteString("\n")
	return b.String()
}

// ParseEnrichmentJSON unmarshals Gemini's structured JSON output into models.Enrichment.
func ParseEnrichmentJSON(rawJSON string, listingID int64, modelUsed string) (*models.Enrichment, error) {
	var e models.Enrichment
	if err := json.Unmarshal([]byte(rawJSON), &e); err != nil {
		return nil, fmt.Errorf("unmarshal enrichment json: %w (raw: %s)", err, rawJSON)
	}
	e.ListingID = listingID
	e.ModelUsed = modelUsed
	e.EnrichedAt = time.Now().UTC()
	e.RawJSON = rawJSON
	if e.RedFlags == nil {
		e.RedFlags = []string{}
	}
	return &e, nil
}

func enrichmentSchema() *genai.Schema {
	return &genai.Schema{
		Type: genai.TypeObject,
		Properties: map[string]*genai.Schema{
			"brand": {
				Type:        genai.TypeString,
				Description: "Bicycle manufacturer/brand (e.g. Specialized, Trek, Surly, Cannondale). Empty string if unknown.",
			},
			"model": {
				Type:        genai.TypeString,
				Description: "Specific bike model name (e.g. Allez Sprint, Cross-Check, Stumpjumper). Empty string if unknown.",
			},
			"year": {
				Type:        genai.TypeInteger,
				Description: "Model year if stated or reliably identifiable (e.g. 2021). Omit if unknown.",
				Nullable:    ptrBool(true),
			},
			"bike_type": {
				Type: genai.TypeString,
				Enum: []string{
					"road", "gravel", "mountain", "hybrid", "commuter",
					"ebike", "cargo", "bmx", "cruiser", "folding",
					"track", "kids", "tandem", "parts_or_accessory", "other",
				},
				Description: "Primary category of the bicycle.",
			},
			"frame_size_raw": {
				Type:        genai.TypeString,
				Description: "Frame size as stated in the listing (e.g. '56cm', 'Large', '19 inch'). Empty if not stated.",
			},
			"frame_size_cm": {
				Type:        genai.TypeNumber,
				Description: "Estimated equivalent frame size in centimeters (e.g. 56). Omit if size cannot be determined.",
				Nullable:    ptrBool(true),
			},
			"rider_height_min_inches": {
				Type:        genai.TypeInteger,
				Description: "Estimated minimum rider height in inches that fits this frame (e.g. 68 for 5'8\"). Omit if unknown.",
				Nullable:    ptrBool(true),
			},
			"rider_height_max_inches": {
				Type:        genai.TypeInteger,
				Description: "Estimated maximum rider height in inches that fits this frame (e.g. 72 for 6'0\"). Omit if unknown.",
				Nullable:    ptrBool(true),
			},
			"frame_material": {
				Type:        genai.TypeString,
				Enum:        []string{"carbon", "aluminum", "steel", "titanium", "other", "unknown"},
				Description: "Frame material.",
			},
			"suspension_type": {
				Type:        genai.TypeString,
				Enum:        []string{"rigid", "front_suspension", "full_suspension", "unknown"},
				Description: "Suspension configuration: rigid (no suspension fork or rear shock), front_suspension (hardtail / suspension fork only), full_suspension (front + rear suspension), or unknown.",
			},
			"wheel_size": {
				Type:        genai.TypeString,
				Description: "Wheel size (e.g. '700c', '650b', '29', '27.5', '26', '20'). Empty if unknown.",
			},
			"tire_width_raw": {
				Type:        genai.TypeString,
				Description: "Tire width as stated or visually estimated (e.g. '38mm', '700x28c', '2.2\"'). Empty if unknown.",
			},
			"tire_width_mm": {
				Type:        genai.TypeNumber,
				Description: "Tire width normalized to millimeters (e.g. 28 for 700x28c, 38 for 38mm, 56 for 2.2\"). Omit if unknown.",
				Nullable:    ptrBool(true),
			},
			"tire_type": {
				Type:        genai.TypeString,
				Enum:        []string{"slick", "semi_slick", "gravel", "knobby", "fat", "unknown"},
				Description: "Tire tread style visible in photos or stated in listing (slick = smooth road/city, semi_slick = smooth center with light side tread, gravel = file/small-knob mixed-surface, knobby = aggressive mountain/MTB lugs, fat = 3.5\"+ fat-bike tires).",
			},
			"groupset": {
				Type:        genai.TypeString,
				Description: "Drivetrain/groupset if mentioned or known for the model (e.g. 'Shimano 105 R7000', 'SRAM Rival', 'Single Speed'). Empty if unknown.",
			},
			"brake_type": {
				Type:        genai.TypeString,
				Enum:        []string{"hydraulic_disc", "mechanical_disc", "rim", "coaster", "other", "unknown"},
				Description: "Brake type.",
			},
			"is_electric": {
				Type:        genai.TypeBoolean,
				Description: "True if this is an electric bike / e-bike.",
			},
			"condition_assessment": {
				Type:        genai.TypeString,
				Enum:        []string{"new", "like_new", "good", "fair", "needs_work", "parts_only", "unknown"},
				Description: "Condition inferred from the listing text and attributes.",
			},
			"is_complete_bike": {
				Type:        genai.TypeBoolean,
				Description: "True if the listing is selling a complete rideable bicycle; false for framesets, parts, accessories, or wanted ads.",
			},
			"estimated_retail_value_usd": {
				Type:        genai.TypeInteger,
				Description: "Approximate original MSRP or typical fair used market value in USD if the model is identifiable. Omit if unknown.",
				Nullable:    ptrBool(true),
			},
			"deal_score": {
				Type:        genai.TypeInteger,
				Description: "1-10 deal rating for the East Bay used market (10 = extraordinary bargain, 5 = fair market price, 1 = overpriced or suspicious). Omit if price is missing.",
				Nullable:    ptrBool(true),
			},
			"deal_notes": {
				Type:        genai.TypeString,
				Description: "Brief 1-sentence explanation of the deal score / value assessment.",
			},
			"summary": {
				Type:        genai.TypeString,
				Description: "Concise 1-2 sentence summary for a buyer scanning listings.",
			},
			"red_flags": {
				Type:        genai.TypeArray,
				Items:       &genai.Schema{Type: genai.TypeString},
				Description: "Potential concerns (e.g. 'missing charger', 'no photos', 'vague description', 'possible stolen/scam', 'needs tune-up'). Empty array if none.",
			},
		},
		Required: []string{
			"brand",
			"model",
			"bike_type",
			"frame_size_raw",
			"frame_material",
			"suspension_type",
			"wheel_size",
			"tire_width_raw",
			"tire_type",
			"groupset",
			"brake_type",
			"is_electric",
			"condition_assessment",
			"is_complete_bike",
			"deal_notes",
			"summary",
			"red_flags",
		},
	}
}

func ptrBool(b bool) *bool {
	return &b
}

