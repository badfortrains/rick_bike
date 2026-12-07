package scraper

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/badfortrains/rick_bike/internal/models"
)

const sampleDetailHTML = `<!doctype html>
<html>
<head>
  <meta name="geo.placename" content="Oakland">
  <meta name="geo.position" content="37.8044;-122.2712">
  <script type="application/ld+json">{"@type":"Product","name":"Specialized Allez 54cm"}</script>
</head>
<body>
  <h1 class="postingtitle">
    <span class="postingtitletext">
      <span id="titletextonly">Specialized Allez Elite 54cm</span>
      - <span class="price">$650</span>
      <small> (oakland lake merritt / grand)</small>
    </span>
  </h1>
  <div id="map" data-latitude="37.8044" data-longitude="-122.2712"></div>
  <div id="thumbs">
    <a href="https://images.craigslist.org/photo1_600x450.jpg"></a>
    <a href="https://images.craigslist.org/photo2_600x450.jpg"></a>
  </div>
  <section id="postingbody">
    <div class="print-information print-qrcode-container">
      <p class="print-qrcode-label">QR Code Link to This Post</p>
    </div>
    Clean 2020 Specialized Allez Elite, 54cm aluminum frame with carbon fork.
    Shimano 105 11-speed drivetrain. Rides great!
  </section>
  <div class="attrgroup">
    <div class="attr"><span class="labl">bicycle type:</span><span class="valu">road</span></div>
    <div class="attr"><span class="labl">frame size:</span><span class="valu">54cm</span></div>
    <span>condition: <b>excellent</b></span>
  </div>
  <p class="postinginfo reveal">posted: <time class="date timeago" datetime="2026-12-05T14:30:00-0800">2026-12-05</time></p>
  <script>var imgList = [{"url":"https://images.craigslist.org/photo1_1200x900.jpg"}];</script>
</body>
</html>`

func TestParseListingDetail(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(sampleDetailHTML))
	if err != nil {
		t.Fatalf("parse html: %v", err)
	}

	stub := models.Listing{
		Source:     models.SourceCraigslist,
		ExternalID: "7899001122",
		URL:        "https://sfbay.craigslist.org/eby/bik/d/oakland-specialized-allez/7899001122.html",
	}

	got := ParseListingDetail(doc, sampleDetailHTML, stub)

	if got.Title != "Specialized Allez Elite 54cm" {
		t.Errorf("title = %q", got.Title)
	}
	if got.Price == nil || *got.Price != 650 {
		t.Errorf("price = %v, want 650", got.Price)
	}
	if got.Location != "oakland lake merritt / grand" {
		t.Errorf("location = %q", got.Location)
	}
	if got.Latitude == nil || *got.Latitude != 37.8044 {
		t.Errorf("lat = %v", got.Latitude)
	}
	if strings.Contains(got.Description, "QR Code") {
		t.Errorf("description should strip QR boilerplate: %q", got.Description)
	}
	if !strings.Contains(got.Description, "Shimano 105") {
		t.Errorf("description missing expected body: %q", got.Description)
	}
	if got.Attributes["bicycle type"] != "road" || got.Attributes["frame size"] != "54cm" || got.Attributes["condition"] != "excellent" {
		t.Errorf("unexpected attributes: %+v", got.Attributes)
	}
	if len(got.ImageURLs) != 3 {
		t.Errorf("expected 3 deduplicated image urls, got %d: %v", len(got.ImageURLs), got.ImageURLs)
	}
	if got.PostedAt == nil {
		t.Errorf("expected PostedAt to be parsed")
	}
	if got.RawJSONLD == "" {
		t.Errorf("expected RawJSONLD to be captured")
	}
}

type fakeChecker struct {
	known   map[string]bool
	touched []string
}

func (f *fakeChecker) HasListing(_ context.Context, _, extID string) (bool, error) {
	return f.known[extID], nil
}

func (f *fakeChecker) TouchListing(_ context.Context, _, extID string) error {
	f.touched = append(f.touched, extID)
	return nil
}

func TestCraigslistScraperEndToEnd(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/eby/bia":
			fmt.Fprintf(w, `<html><body><ol class="cl-static-search-results">
				<li class="cl-static-search-result" title="Known Bike">
					<a href="%s/eby/bik/d/known/1111111111.html">
						<div class="title">Known Bike</div>
						<div class="details"><div class="price">$300</div><div class="location">(berkeley)</div></div>
					</a>
				</li>
				<li class="cl-static-search-result" title="New Bike">
					<a href="%s/view/d/oakland-specialized-allez/q6DZcr3W9otG7ifhYoqNfs">
						<div class="title">New Bike</div>
						<div class="details"><div class="price">$650</div><div class="location">(oakland)</div></div>
					</a>
				</li>
			</ol></body></html>`, srv.URL, srv.URL)
		case "/view/d/oakland-specialized-allez/q6DZcr3W9otG7ifhYoqNfs":
			fmt.Fprint(w, sampleDetailHTML)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	checker := &fakeChecker{known: map[string]bool{"1111111111": true}}
	s := NewCraigslistScraper(CraigslistOptions{
		SearchURLs:   []string{srv.URL + "/search/eby/bia"},
		RequestDelay: 0,
		HTTPClient:   srv.Client(),
	})

	res, err := s.Scrape(context.Background(), checker)
	if err != nil {
		t.Fatalf("Scrape failed: %v", err)
	}
	if res.TotalFound != 2 {
		t.Errorf("TotalFound = %d, want 2", res.TotalFound)
	}
	if res.SkippedKnown != 1 {
		t.Errorf("SkippedKnown = %d, want 1", res.SkippedKnown)
	}
	if len(checker.touched) != 1 || checker.touched[0] != "1111111111" {
		t.Errorf("expected known listing to be touched, got %v", checker.touched)
	}
	if len(res.Listings) != 1 || res.Listings[0].ExternalID != "q6DZcr3W9otG7ifhYoqNfs" {
		t.Fatalf("expected 1 new listing (q6DZcr3W9otG7ifhYoqNfs), got %+v", res.Listings)
	}
}
