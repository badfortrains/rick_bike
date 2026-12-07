package enricher

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/badfortrains/rick_bike/internal/models"
	"google.golang.org/genai"
)

func TestBuildPromptAndParseJSON(t *testing.T) {
	price := 900
	l := models.Listing{
		ID:          42,
		Source:      models.SourceCraigslist,
		Title:       "Trek Checkpoint ALR 5 56cm",
		Price:       &price,
		PriceText:   "$900",
		Location:    "berkeley",
		Description: "2022 Checkpoint ALR 5 with GRX 810, hydraulic disc brakes, tubeless 40mm tires.",
		Attributes: map[string]string{
			"bicycle type": "gravel",
			"frame size":   "56cm",
		},
		ImageURLs: []string{"a.jpg", "b.jpg"},
	}

	prompt := BuildPrompt(l, 2)
	for _, want := range []string{
		"Trek Checkpoint ALR 5",
		"$900",
		"berkeley",
		"2 attached photo(s)",
		"Total listing photos: 2 (attached to this request: 2)",
		"bicycle type: gravel",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}

	raw := `{
		"brand": "Trek",
		"model": "Checkpoint ALR 5",
		"year": 2022,
		"bike_type": "gravel",
		"frame_size_raw": "56cm",
		"frame_size_cm": 56,
		"rider_height_min_inches": 68,
		"rider_height_max_inches": 71,
		"frame_material": "aluminum",
		"suspension_type": "rigid",
		"wheel_size": "700c",
		"tire_width_raw": "40mm",
		"tire_width_mm": 40,
		"tire_type": "gravel",
		"groupset": "Shimano GRX 810",
		"brake_type": "hydraulic_disc",
		"is_electric": false,
		"condition_assessment": "good",
		"is_complete_bike": true,
		"estimated_retail_value_usd": 2400,
		"deal_score": 9,
		"deal_notes": "Strong deal for a 2022 GRX gravel bike.",
		"summary": "2022 56cm aluminum Trek Checkpoint ALR 5 with GRX 810 hydraulic disc.",
		"red_flags": []
	}`

	e, err := ParseEnrichmentJSON(raw, l.ID, "gemini-2.5-flash")
	if err != nil {
		t.Fatalf("ParseEnrichmentJSON failed: %v", err)
	}
	if e.ListingID != 42 || e.Brand != "Trek" || e.BikeType != "gravel" || e.SuspensionType != "rigid" || e.TireType != "gravel" || e.TireWidthMM == nil || *e.TireWidthMM != 40 {
		t.Errorf("unexpected enrichment: %+v", e)
	}
	if e.DealScore == nil || *e.DealScore != 9 {
		t.Errorf("deal_score = %v, want 9", e.DealScore)
	}
}

func TestFetchImageParts(t *testing.T) {
	// Minimal valid 1x1 PNG header bytes (triggers image/png detection).
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	}
	jpegBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/img1_600x450.jpg":
			w.Header().Set("Content-Type", "image/jpeg; charset=binary")
			_, _ = w.Write(jpegBytes)
		case "/img2.png":
			// No Content-Type header; rely on http.DetectContentType
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(pngBytes)
		case "/img3_600x450.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(jpegBytes)
		case "/not-image":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>nope</html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	g := &GeminiEnricher{
		maxImages:  2,
		httpClient: srv.Client(),
		log:        slog.Default(),
	}

	urls := []string{
		srv.URL + "/thumb_50x50c.jpg", // should be skipped as tiny thumb
		srv.URL + "/missing.jpg",      // 404 -> skipped gracefully
		srv.URL + "/not-image",        // HTML -> skipped gracefully
		srv.URL + "/img1_600x450.jpg", // #1 kept (image/jpeg)
		srv.URL + "/img2.png",         // #2 kept (image/png)
		srv.URL + "/img3_600x450.jpg", // beyond maxImages=2 -> not included
	}

	parts := g.fetchImageParts(context.Background(), urls)
	if len(parts) != 2 {
		t.Fatalf("expected 2 image parts, got %d", len(parts))
	}
	if parts[0].InlineData == nil || parts[0].InlineData.MIMEType != "image/jpeg" {
		t.Errorf("part[0] unexpected: %+v", parts[0].InlineData)
	}
	if parts[1].InlineData == nil || parts[1].InlineData.MIMEType != "image/png" {
		t.Errorf("part[1] unexpected: %+v", parts[1].InlineData)
	}

	// Verify maxImages=0 disables image fetching completely.
	g.maxImages = 0
	if got := g.fetchImageParts(context.Background(), urls); len(got) != 0 {
		t.Errorf("expected 0 parts when maxImages=0, got %d", len(got))
	}
}

func TestResolveBackend(t *testing.T) {
	cases := []struct {
		configured string
		want       genai.Backend
	}{
		{"", genai.BackendGeminiAPI},
		{"gemini", genai.BackendGeminiAPI},
		{"vertex", genai.BackendVertexAI},
		{"VERTEXAI", genai.BackendVertexAI},
	}
	for _, tc := range cases {
		if got := resolveBackend(tc.configured); got != tc.want {
			t.Errorf("resolveBackend(%q) = %v, want %v", tc.configured, got, tc.want)
		}
	}
}

func TestParseThinkingLevel(t *testing.T) {
	valid := map[string]genai.ThinkingLevel{
		"low":     genai.ThinkingLevelLow,
		"LOW":     genai.ThinkingLevelLow,
		"medium":  genai.ThinkingLevelMedium,
		"high":    genai.ThinkingLevelHigh,
		"xhigh":   genai.ThinkingLevelXhigh,
		"minimal": genai.ThinkingLevelMinimal,
		"":        "",
		"default": "",
	}
	for in, want := range valid {
		got, err := parseThinkingLevel(in)
		if err != nil || got != want {
			t.Errorf("parseThinkingLevel(%q) = (%v, %v), want (%v, nil)", in, got, err, want)
		}
	}
	if _, err := parseThinkingLevel("bogus"); err == nil {
		t.Errorf("expected error for invalid thinking level")
	}
}

func TestParseMediaResolution(t *testing.T) {
	valid := map[string]genai.MediaResolution{
		"low":     genai.MediaResolutionLow,
		"medium":  genai.MediaResolutionMedium,
		"MEDIUM":  genai.MediaResolutionMedium,
		"high":    genai.MediaResolutionHigh,
		"":        "",
		"default": "",
	}
	for in, want := range valid {
		got, err := parseMediaResolution(in)
		if err != nil || got != want {
			t.Errorf("parseMediaResolution(%q) = (%v, %v), want (%v, nil)", in, got, err, want)
		}
	}
	if _, err := parseMediaResolution("bogus"); err == nil {
		t.Errorf("expected error for invalid media resolution")
	}
}

func TestEstimateCostUSD(t *testing.T) {
	// gemini-4-hydrogen: $1.50/M uncached in, $0.075/M cached in, $7.50/M out+thoughts
	// 2000 prompt (500 cached -> 1500 uncached), 300 thoughts, 200 output
	got := EstimateCostUSD("gemini-4-hydrogen", 2000, 500, 300, 200)
	want := (1500*1.50 + 500*0.075 + 500*7.50) / 1_000_000.0
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("EstimateCostUSD = %.9f, want %.9f", got, want)
	}
	if unknown := EstimateCostUSD("unknown-model", 1000, 0, 100, 100); unknown != 0 {
		t.Errorf("expected 0 for unknown model, got %f", unknown)
	}
}
