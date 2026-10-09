package gifs

// The two provider adapters.
//
// Each one exists only to translate a different JSON shape into Result; the
// rules about what may be returned, how much, and what a url has to survive are
// shared in gifs.go, so a third provider is one file here and nothing else.

import (
	"context"
	"fmt"
)

// ---------------------------------------------------------------------------
// Tenor
// ---------------------------------------------------------------------------

// tenor hits the v2 search API.
//
// The response carries a renditions map rather than fixed fields, so picking one
// is a choice rather than a lookup. media_formats.gif is what gets sent and
// tinygif is what the grid previews: they are the same animation at two sizes,
// and asking for the large one twenty times in a picker is the expensive way to
// build a UI.
type tenor struct {
	baseProvider
}

type tenorRendition struct {
	URL    string  `json:"url"`
	Width  flexInt `json:"width"`
	Height flexInt `json:"height"`
}

type tenorResponse struct {
	Results []struct {
		ID           string                    `json:"id"`
		MediaFormats map[string]tenorRendition `json:"media_formats"`
	} `json:"results"`
}

// Search implements Provider.
func (t *tenor) Search(ctx context.Context, q string) ([]Result, error) {
	q, ok := normalizeQuery(q)
	if !ok {
		return nil, ErrQueryRequired
	}
	endpoint := "https://tenor.googleapis.com/v2/search?key=" + queryEscape(t.key) +
		"&q=" + queryEscape(q) +
		"&limit=" + fmt.Sprint(maxResults) +
		// The client asks for a country code on every request otherwise, which is
		// a parameter that changes ranking per region; left unset the provider
		// treats it as unset too rather than guessing.
		"&media_filter=" + queryEscape("gif,tinygif")
	var resp tenorResponse
	if err := t.fetch(ctx, endpoint, &resp); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(resp.Results))
	for _, r := range resp.Results {
		media, hasMedia := r.MediaFormats["gif"]
		preview, hasPreview := r.MediaFormats["tinygif"]
		// Either rendition alone is usable: a result with only a preview still
		// animates in the grid, and one with only a full-size gif still sends.
		// Requiring both would silently drop results for reasons the caller
		// cannot see.
		if !hasMedia && !hasPreview {
			continue
		}
		res := Result{
			ID:         r.ID,
			MediaURL:   media.URL,
			PreviewURL: preview.URL,
			Width:      int32(media.Width),
			Height:     int32(media.Height),
		}
		if res.Width == 0 || res.Height == 0 {
			// Prefer the preview's dimensions over nothing at all; a ratio
			// computed from the small rendition is the same ratio.
			res.Width, res.Height = int32(preview.Width), int32(preview.Height)
		}
		if v, ok := vetted(res); ok {
			out = append(out, v)
		}
	}
	return trim(out), nil
}

// ---------------------------------------------------------------------------
// Giphy
// ---------------------------------------------------------------------------

// giphy hits the v1 search API, which nests renditions under an images map
// keyed by size name. The names are the API's, so they are spelled out here
// rather than ranged over: silently taking whichever key happens to be first
// would send whatever rendition the provider chose to add next.
type giphy struct {
	baseProvider
}

type giphyImage struct {
	URL    string  `json:"url"`
	Width  flexInt `json:"width"`
	Height flexInt `json:"height"`
}

type giphyResponse struct {
	Data []struct {
		ID     string                `json:"id"`
		Images map[string]giphyImage `json:"images"`
	} `json:"data"`
}

// Search implements Provider.
func (g *giphy) Search(ctx context.Context, q string) ([]Result, error) {
	q, ok := normalizeQuery(q)
	if !ok {
		return nil, ErrQueryRequired
	}
	endpoint := "https://api.giphy.com/v1/gifs/search?api_key=" + queryEscape(g.key) +
		"&q=" + queryEscape(q) +
		"&limit=" + fmt.Sprint(maxResults) +
		// Without this the response carries an unrelated rating, and every
		// result is filtered client-side into a mostly-empty grid.
		"&rating=pg"
	var resp giphyResponse
	if err := g.fetch(ctx, endpoint, &resp); err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(resp.Data))
	for _, r := range resp.Data {
		media := pickGiphy(r.Images, "downsized_medium", "downsized", "original")
		preview := pickGiphy(r.Images, "fixed_height_small", "fixed_height", "preview_gif")
		if media == nil && preview == nil {
			continue
		}
		res := Result{ID: r.ID}
		if media != nil {
			res.MediaURL, res.Width, res.Height = media.URL, int32(media.Width), int32(media.Height)
		}
		if preview != nil {
			res.PreviewURL = preview.URL
			if res.Width == 0 || res.Height == 0 {
				res.Width, res.Height = int32(preview.Width), int32(preview.Height)
			}
		}
		if v, ok := vetted(res); ok {
			out = append(out, v)
		}
	}
	return trim(out), nil
}

// pickGiphy returns the first named rendition present, or nil.
//
// Ordering is explicit rather than sorted so the choice is readable: each name
// is a size the provider documents, listed best-first for its use.
func pickGiphy(images map[string]giphyImage, names ...string) *giphyImage {
	for _, n := range names {
		if img, ok := images[n]; ok && img.URL != "" {
			return &img
		}
	}
	return nil
}
