package scraper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/badfortrains/rick_bike/internal/models"
)

var (
	reLegacyPostID = regexp.MustCompile(`/(\d+)\.html`)
	reViewPostID   = regexp.MustCompile(`/view/d/[^/]+/([A-Za-z0-9_-]+)/?(?:\?.*)?$`)
	reDigits       = regexp.MustCompile(`\d+`)
	reImgList      = regexp.MustCompile(`var\s+imgList\s*=\s*(\[.*?\]);`)
	reMultiWS      = regexp.MustCompile(`[ \t]+`)
	reManyNL       = regexp.MustCompile(`\n{3,}`)
)

// CraigslistOptions configures the Craigslist scraper.
type CraigslistOptions struct {
	SearchURLs     []string
	RequestDelay   time.Duration
	MaxNewListings int
	ForceRefetch   bool
	UserAgent      string
	HTTPClient     *http.Client
	Logger         *slog.Logger
}

// CraigslistScraper scrapes Craigslist search result pages and individual listings.
type CraigslistScraper struct {
	opts   CraigslistOptions
	client *http.Client
	log    *slog.Logger
}

// NewCraigslistScraper constructs a CraigslistScraper with sensible defaults.
func NewCraigslistScraper(opts CraigslistOptions) *CraigslistScraper {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if opts.UserAgent == "" {
		opts.UserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	return &CraigslistScraper{
		opts:   opts,
		client: client,
		log:    logger,
	}
}

func (c *CraigslistScraper) Name() string {
	return models.SourceCraigslist
}

// Scrape fetches each configured search URL, deduplicates against already-stored
// listings (unless ForceRefetch is set), and retrieves full details for new ones.
func (c *CraigslistScraper) Scrape(ctx context.Context, checker ExistingChecker) (*ScrapeResult, error) {
	result := &ScrapeResult{}
	seenInRun := make(map[string]struct{})
	fetchedNew := 0

	for urlIdx, searchURL := range c.opts.SearchURLs {
		if urlIdx > 0 {
			if err := sleepCtx(ctx, c.opts.RequestDelay); err != nil {
				return result, err
			}
		}

		c.log.Info("fetching craigslist search page", "url", searchURL)
		doc, err := c.fetchDocument(ctx, searchURL)
		if err != nil {
			return result, fmt.Errorf("fetch search page %s: %w", searchURL, err)
		}

		stubs := ParseSearchResults(doc)
		c.log.Info("parsed search results", "url", searchURL, "count", len(stubs))
		result.TotalFound += len(stubs)

		for _, stub := range stubs {
			if stub.ExternalID == "" {
				continue
			}
			if _, dup := seenInRun[stub.ExternalID]; dup {
				continue
			}
			seenInRun[stub.ExternalID] = struct{}{}

			if !c.opts.ForceRefetch && checker != nil {
				exists, err := checker.HasListing(ctx, models.SourceCraigslist, stub.ExternalID)
				if err != nil {
					c.log.Warn("check existing listing failed", "id", stub.ExternalID, "err", err)
				} else if exists {
					result.SkippedKnown++
					if err := checker.TouchListing(ctx, models.SourceCraigslist, stub.ExternalID); err != nil {
						c.log.Warn("touch existing listing failed", "id", stub.ExternalID, "err", err)
					}
					continue
				}
			}

			if c.opts.MaxNewListings > 0 && fetchedNew >= c.opts.MaxNewListings {
				c.log.Info("reached max new listings cap", "limit", c.opts.MaxNewListings)
				return result, nil
			}

			if err := sleepCtx(ctx, c.opts.RequestDelay); err != nil {
				return result, err
			}

			detailDoc, rawHTML, err := c.fetchDocumentWithRaw(ctx, stub.URL)
			if err != nil {
				c.log.Warn("failed to fetch listing detail", "id", stub.ExternalID, "url", stub.URL, "err", err)
				result.DetailErrors++
				continue
			}

			listing := ParseListingDetail(detailDoc, rawHTML, stub)
			result.Listings = append(result.Listings, listing)
			fetchedNew++
		}
	}

	return result, nil
}

func (c *CraigslistScraper) fetchDocument(ctx context.Context, targetURL string) (*goquery.Document, error) {
	doc, _, err := c.fetchDocumentWithRaw(ctx, targetURL)
	return doc, err
}

func (c *CraigslistScraper) fetchDocumentWithRaw(ctx context.Context, targetURL string) (*goquery.Document, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("unexpected status %d for %s", resp.StatusCode, targetURL)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		return nil, "", fmt.Errorf("read body: %w", err)
	}
	raw := string(bodyBytes)

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	if err != nil {
		return nil, "", fmt.Errorf("parse html: %w", err)
	}
	return doc, raw, nil
}

// ParseSearchResults extracts listing stubs from Craigslist's server-rendered
// <ol class="cl-static-search-results"> block.
func ParseSearchResults(doc *goquery.Document) []models.Listing {
	var listings []models.Listing

	doc.Find("ol.cl-static-search-results li.cl-static-search-result").Each(func(_ int, s *goquery.Selection) {
		href, ok := s.Find("a").First().Attr("href")
		if !ok || strings.TrimSpace(href) == "" {
			return
		}
		href = strings.TrimSpace(href)
		extID := extractPostID(href)
		if extID == "" {
			return
		}

		title := strings.TrimSpace(s.Find("div.title").First().Text())
		if title == "" {
			title, _ = s.Attr("title")
			title = strings.TrimSpace(title)
		}

		priceText := strings.TrimSpace(s.Find("div.price").First().Text())
		location := cleanLocation(s.Find("div.location").First().Text())

		listings = append(listings, models.Listing{
			Source:     models.SourceCraigslist,
			ExternalID: extID,
			URL:        href,
			Title:      title,
			Price:      parsePrice(priceText),
			PriceText:  priceText,
			Location:   location,
		})
	})

	return listings
}

// ParseListingDetail merges full details from an individual Craigslist posting page
// into the stub listing from the search results.
func ParseListingDetail(doc *goquery.Document, rawHTML string, stub models.Listing) models.Listing {
	l := stub
	now := time.Now().UTC()
	l.FirstScrapedAt = now
	l.LastSeenAt = now
	if l.Source == "" {
		l.Source = models.SourceCraigslist
	}
	if l.Attributes == nil {
		l.Attributes = make(map[string]string)
	}

	if title := strings.TrimSpace(doc.Find("#titletextonly").First().Text()); title != "" {
		l.Title = title
	}

	if priceText := strings.TrimSpace(doc.Find("span.price").First().Text()); priceText != "" {
		l.PriceText = priceText
		if p := parsePrice(priceText); p != nil {
			l.Price = p
		}
	}

	if loc := cleanLocation(doc.Find(".postingtitletext small").First().Text()); loc != "" {
		l.Location = loc
	} else if loc, ok := doc.Find(`meta[name="geo.placename"]`).Attr("content"); ok && strings.TrimSpace(loc) != "" && l.Location == "" {
		l.Location = strings.TrimSpace(loc)
	}

	// Coordinates from #map element or geo.position meta tag.
	if mapSel := doc.Find("#map").First(); mapSel.Length() > 0 {
		if latStr, ok := mapSel.Attr("data-latitude"); ok {
			if lat, err := strconv.ParseFloat(strings.TrimSpace(latStr), 64); err == nil {
				l.Latitude = &lat
			}
		}
		if lngStr, ok := mapSel.Attr("data-longitude"); ok {
			if lng, err := strconv.ParseFloat(strings.TrimSpace(lngStr), 64); err == nil {
				l.Longitude = &lng
			}
		}
	}
	if l.Latitude == nil || l.Longitude == nil {
		if pos, ok := doc.Find(`meta[name="geo.position"]`).Attr("content"); ok {
			parts := strings.Split(pos, ";")
			if len(parts) == 2 {
				if lat, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64); err == nil {
					if lng, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64); err == nil {
						l.Latitude = &lat
						l.Longitude = &lng
					}
				}
			}
		}
	}

	// Posting body description (strip Craigslist's QR print boilerplate).
	bodySel := doc.Find("#postingbody").First().Clone()
	bodySel.Find(".print-information").Remove()
	l.Description = cleanDescription(bodySel.Text())

	// Timestamps (posted / updated).
	doc.Find(".postinginfo time.date").Each(func(i int, s *goquery.Selection) {
		dt, ok := s.Attr("datetime")
		if !ok {
			return
		}
		parsed, err := parseCLTime(dt)
		if err != nil {
			return
		}
		parentText := strings.ToLower(s.Parent().Text())
		switch {
		case strings.Contains(parentText, "updated"):
			l.UpdatedAt = &parsed
		case strings.Contains(parentText, "posted") || l.PostedAt == nil:
			l.PostedAt = &parsed
		}
	})

	// Structured attributes from .attrgroup blocks.
	doc.Find(".attrgroup .attr, .attrgroup span").Each(func(_ int, s *goquery.Selection) {
		// Handle modern <div class="attr"> with .labl / .valu children.
		labl := strings.TrimSpace(strings.TrimSuffix(s.Find(".labl").First().Text(), ":"))
		valu := strings.TrimSpace(s.Find(".valu").First().Text())
		if labl != "" && valu != "" {
			l.Attributes[strings.ToLower(labl)] = valu
			return
		}

		// Handle classic <span>key: <b>value</b></span> format.
		if s.Is("span") && s.Find(".labl").Length() == 0 && s.Parent().HasClass("attrgroup") {
			txt := strings.TrimSpace(s.Text())
			if k, v, found := strings.Cut(txt, ":"); found {
				k = strings.ToLower(strings.TrimSpace(k))
				v = strings.TrimSpace(v)
				if k != "" && v != "" {
					l.Attributes[k] = v
				}
			}
		}
	})

	// Images: try JS imgList first, then #thumbs links, then og:image.
	l.ImageURLs = extractImages(doc, rawHTML)

	// Embedded JSON-LD: prefer #ld_posting_data over breadcrumb JSON-LD.
	if txt := strings.TrimSpace(doc.Find(`script#ld_posting_data`).First().Text()); txt != "" {
		l.RawJSONLD = txt
	} else {
		doc.Find(`script[type="application/ld+json"]`).Each(func(_ int, s *goquery.Selection) {
			if l.RawJSONLD == "" {
				if txt := strings.TrimSpace(s.Text()); txt != "" {
					l.RawJSONLD = txt
				}
			}
		})
	}

	return l
}

func extractImages(doc *goquery.Document, rawHTML string) []string {
	seen := make(map[string]struct{})
	var urls []string
	add := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		urls = append(urls, u)
	}

	if m := reImgList.FindStringSubmatch(rawHTML); len(m) == 2 {
		var items []struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal([]byte(m[1]), &items); err == nil {
			for _, it := range items {
				add(it.URL)
			}
		}
	}

	doc.Find("#thumbs a").Each(func(_ int, s *goquery.Selection) {
		if href, ok := s.Attr("href"); ok {
			add(href)
		}
	})

	if len(urls) == 0 {
		if og, ok := doc.Find(`meta[property="og:image"]`).Attr("content"); ok {
			add(og)
		}
	}
	return urls
}

func extractPostID(u string) string {
	if m := reViewPostID.FindStringSubmatch(u); len(m) == 2 {
		return m[1]
	}
	if m := reLegacyPostID.FindStringSubmatch(u); len(m) == 2 {
		return m[1]
	}
	return ""
}

func parsePrice(s string) *int {
	s = strings.ReplaceAll(s, ",", "")
	m := reDigits.FindString(s)
	if m == "" {
		return nil
	}
	v, err := strconv.Atoi(m)
	if err != nil {
		return nil
	}
	return &v
}

func cleanLocation(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "(")
	s = strings.TrimSuffix(s, ")")
	return strings.TrimSpace(s)
}

func cleanDescription(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(reMultiWS.ReplaceAllString(line, " "))
	}
	joined := strings.TrimSpace(strings.Join(lines, "\n"))
	return reManyNL.ReplaceAllString(joined, "\n\n")
}

func parseCLTime(raw string) (time.Time, error) {
	layouts := []string{
		time.RFC3339,
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02 15:04",
	}
	raw = strings.TrimSpace(raw)
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized time format: %q", raw)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
